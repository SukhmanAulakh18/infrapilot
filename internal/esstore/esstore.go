// Package esstore is the Elasticsearch reconciler backend. An approved ES
// request becomes one composable index template named ip-<pattern>, which
// applies the approved shard, replica and lifecycle settings to every index
// matching the tenant's pattern. Templates are the right unit: PUT is
// idempotent, indices created later inherit the settings, and nothing is
// created that the tenant has not been approved for.
//
// ILM policies are platform-owned and shared; this backend only references one,
// it never creates or edits them.
package esstore

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/SukhmanAulakh18/infrapilot/internal/policy"
	"github.com/SukhmanAulakh18/infrapilot/internal/reconciler"
)

type Backend struct {
	BaseURL string // e.g. http://127.0.0.1:9200
	APIKey  string // optional; sent as "ApiKey <key>"
	HTTP    *http.Client
	Fence   reconciler.Fence
}

func New(baseURL, apiKey string, f reconciler.Fence) *Backend {
	return &Backend{BaseURL: strings.TrimRight(baseURL, "/"), APIKey: apiKey, Fence: f,
		HTTP: &http.Client{Timeout: 15 * time.Second}}
}

var unsafe = regexp.MustCompile(`[^a-z0-9._-]+`)

// TemplateName is deterministic so repeated applies address the same object.
func TemplateName(pattern string) string {
	return "ip-" + strings.Trim(unsafe.ReplaceAllString(strings.ToLower(pattern), "-"), "-")
}

func shards(sp policy.Request) int {
	if sp.ShardSizeGB > 0 && sp.ExpectedStorageGB > 0 {
		return max(1, int(math.Ceil(sp.ExpectedStorageGB/sp.ShardSizeGB)))
	}
	return 1
}

// Patterns are the index names one request covers: the name itself and the
// indices that start with it plus "-" (rollover and daily indices such as
// acme-logs-000001). The tenant prefix keeps tenants apart.
func Patterns(name string) []string { return []string{name, name + "-*"} }

// Priority makes the longest name win where two requests of one tenant overlap
// (acme-logs and acme-logs-eu): Elasticsearch refuses overlapping templates of the
// same priority, and applies only the highest one to an index.
func Priority(name string) int { return len(name) }

// Body builds the template document. Exported so tests and docs can show it.
func Body(d reconciler.Desired) map[string]any {
	settings := map[string]any{
		"number_of_shards":   shards(d.Spec),
		"number_of_replicas": d.Spec.Replicas,
	}
	if d.Spec.ILMPolicy != "" {
		settings["index.lifecycle.name"] = d.Spec.ILMPolicy
	}
	return map[string]any{
		"index_patterns": Patterns(d.Spec.Name),
		"priority":       Priority(d.Spec.Name),
		"template":       map[string]any{"settings": settings},
		"_meta":          map[string]any{"managed_by": "infrapilot", "request_id": d.ID, "tenant": d.Spec.Tenant},
	}
}

func (b *Backend) do(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var r io.Reader
	if body != nil {
		j, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		r = bytes.NewReader(j)
	}
	req, err := http.NewRequestWithContext(ctx, method, b.BaseURL+path, r)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if b.APIKey != "" {
		req.Header.Set("Authorization", "ApiKey "+b.APIKey)
	}
	resp, err := b.HTTP.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, out, nil
}

func (b *Backend) Has(ctx context.Context, d reconciler.Desired) (bool, error) {
	code, body, err := b.do(ctx, http.MethodGet, "/_index_template/"+url.PathEscape(TemplateName(d.Spec.Name)), nil)
	switch {
	case err != nil:
		return false, err
	case code == http.StatusOK:
		return true, nil
	case code == http.StatusNotFound:
		return false, nil
	}
	return false, fmt.Errorf("elasticsearch GET template: status %d: %.200s", code, body)
}

func (b *Backend) Apply(ctx context.Context, token uint64, d reconciler.Desired) error {
	if d.Spec.Type != policy.ES {
		return fmt.Errorf("elasticsearch backend cannot apply %q", d.Spec.Type)
	}
	// Fence first. The check and the write are not one atomic step, but the
	// write is idempotent and derived only from the approved request, so a
	// stale writer that slips through repeats work that is already authorized.
	if err := b.Fence.Advance(ctx, token); err != nil {
		return err
	}
	code, body, err := b.do(ctx, http.MethodPut, "/_index_template/"+url.PathEscape(TemplateName(d.Spec.Name)), Body(d))
	if err != nil {
		return err
	}
	if code != http.StatusOK {
		return fmt.Errorf("elasticsearch PUT template: status %d: %.200s", code, body)
	}
	return nil
}

// Retire removes the index template InfraPilot created. It deliberately does NOT
// delete any index: indices that already exist hold the team's data, and a wildcard
// delete is exactly the kind of command that must never be automatic. The data stays,
// owned by the team, and no new index follows the template. A template that is
// already gone counts as retired.
func (b *Backend) Retire(ctx context.Context, token uint64, d reconciler.Desired) error {
	if d.Spec.Type != policy.ES {
		return fmt.Errorf("elasticsearch backend cannot retire %q", d.Spec.Type)
	}
	if err := b.Fence.Advance(ctx, token); err != nil {
		return err
	}
	code, body, err := b.do(ctx, http.MethodDelete, "/_index_template/"+url.PathEscape(TemplateName(d.Spec.Name)), nil)
	if err != nil {
		return err
	}
	if code != http.StatusOK && code != http.StatusNotFound {
		return fmt.Errorf("elasticsearch DELETE template: status %d: %.200s", code, body)
	}
	return nil
}

// Repair rewrites the template from the approved spec. PUT replaces it whole, so
// this also removes any out-of-band change to the template. Indices that already
// exist keep the settings they were created with; only new indices follow it.
func (b *Backend) Repair(ctx context.Context, token uint64, d reconciler.Desired) error {
	return b.Apply(ctx, token, d)
}

// Drift lists how the live template differs from the approved one: index
// patterns, shard count, replicas and the ILM policy reference. Detection only.
func (b *Backend) Drift(ctx context.Context, d reconciler.Desired) ([]string, error) {
	code, body, err := b.do(ctx, http.MethodGet, "/_index_template/"+url.PathEscape(TemplateName(d.Spec.Name)), nil)
	if err != nil {
		return nil, err
	}
	if code != http.StatusOK {
		return nil, fmt.Errorf("elasticsearch GET template: status %d: %.200s", code, body)
	}
	var doc struct {
		Templates []struct {
			T struct {
				Patterns []string       `json:"index_patterns"`
				Priority *int           `json:"priority"`
				Meta     map[string]any `json:"_meta"`
				Template struct {
					Settings map[string]any `json:"settings"`
				} `json:"template"`
			} `json:"index_template"`
		} `json:"index_templates"`
	}
	if err := json.Unmarshal(body, &doc); err != nil || len(doc.Templates) != 1 {
		return nil, fmt.Errorf("unexpected template response: %v", err)
	}
	live := flatten("", doc.Templates[0].T.Template.Settings)
	var out []string
	if got, want := strings.Join(doc.Templates[0].T.Patterns, ","), strings.Join(Patterns(d.Spec.Name), ","); got != want {
		out = append(out, reconciler.Differs("index patterns", fmt.Sprint(want), fmt.Sprint(got)))
	}
	if got := doc.Templates[0].T.Priority; got == nil || *got != Priority(d.Spec.Name) {
		out = append(out, reconciler.Differs("priority", fmt.Sprint(Priority(d.Spec.Name)), fmt.Sprint(got)))
	}
	for k, w := range map[string]string{"request_id": d.ID, "tenant": d.Spec.Tenant} {
		if got, _ := doc.Templates[0].T.Meta[k].(string); got != w {
			out = append(out, reconciler.Differs("tag "+k, fmt.Sprint(w), fmt.Sprint(got)))
		}
	}
	want := map[string]string{
		"index.number_of_shards":   fmt.Sprint(shards(d.Spec)),
		"index.number_of_replicas": fmt.Sprint(d.Spec.Replicas),
	}
	if d.Spec.ILMPolicy != "" {
		want["index.lifecycle.name"] = d.Spec.ILMPolicy
	}
	for _, k := range []string{"index.lifecycle.name", "index.number_of_replicas", "index.number_of_shards"} {
		w, ok := want[k]
		if !ok {
			continue
		}
		if l := live[k]; l != w {
			out = append(out, reconciler.Differs(settingLabel[k], w, l))
		}
	}
	return out, nil
}

var settingLabel = map[string]string{
	"index.lifecycle.name":     "lifecycle policy",
	"index.number_of_replicas": "replicas",
	"index.number_of_shards":   "shards",
}

// flatten turns ES's nested or dotted settings into one "index.x.y" -> string
// map, so both response shapes compare the same way.
func flatten(prefix string, m map[string]any) map[string]string {
	out := map[string]string{}
	var walk func(p string, v any)
	walk = func(p string, v any) {
		if sub, ok := v.(map[string]any); ok {
			for k, x := range sub {
				if p == "" {
					walk(k, x)
				} else {
					walk(p+"."+k, x)
				}
			}
			return
		}
		key := p
		if !strings.HasPrefix(key, "index.") {
			key = "index." + key
		}
		out[key] = fmt.Sprint(v)
	}
	walk(prefix, m)
	return out
}

var (
	_ reconciler.Backend       = (*Backend)(nil)
	_ reconciler.DriftDetector = (*Backend)(nil)
	_ reconciler.Repairer      = (*Backend)(nil)
	_ reconciler.Retirer       = (*Backend)(nil)
)
