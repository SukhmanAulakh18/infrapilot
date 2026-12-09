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
		"index_patterns": []string{d.Spec.Name},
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

var _ reconciler.Backend = (*Backend)(nil)
