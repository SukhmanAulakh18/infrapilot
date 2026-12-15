// Command infrapilot-load measures how a running InfraPilot answers many people at once, so a
// scaling claim can be backed by a number you can reproduce. Workers send requests back to back
// for a fixed time, spreading them over the tokens (one token is one person); the summary shows
// throughput, latency percentiles and every status code seen.
//
//	infrapilot-load -base http://127.0.0.1:8085 -tokens tokens.txt -mode me -workers 64 -duration 20s
//
// Modes: me and quota and requests are reads; plan is a dry run (policy, quota, capacity and
// cost, nothing stored); submit stores a real request for every call, so only point it at a
// throwaway install. The API limits each person to 10 requests a second (burst 20), so use
// many tokens (about 20 per worker keeps every person under it): a 429 is counted and reported, never hidden. Tokens come from a file, one per
// line, made with cmd/infrapilot-token (see docs/LOAD.md).
package main

import (
	"bufio"
	"bytes"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

type result struct {
	lat    time.Duration
	status int // 0 means the request itself failed (timeout, refused)
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("infrapilot-load", flag.ContinueOnError)
	fs.SetOutput(stderr)
	base := fs.String("base", "http://127.0.0.1:8085", "API address")
	tokens := fs.String("tokens", "", "file with one token per line (required)")
	mode := fs.String("mode", "me", "me | quota | requests | plan | submit")
	workers := fs.Int("workers", 32, "people acting at once")
	dur := fs.Duration("duration", 20*time.Second, "how long to run")
	tenant := fs.String("tenant", "acme", "team used by plan and submit")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	toks, err := readTokens(*tokens)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	if *workers < 1 || *dur <= 0 || len(toks) == 0 {
		fmt.Fprintln(stderr, "need at least one worker, a positive duration and one token")
		return 2
	}
	res, elapsed, err := drive(*base, *mode, *tenant, toks, *workers, *dur)
	if err != nil {
		fmt.Fprintln(stderr, err)
		return 2
	}
	fmt.Fprint(stdout, summarize(*mode, *workers, len(toks), res, elapsed))
	return 0
}

func readTokens(path string) ([]string, error) {
	if path == "" {
		return nil, fmt.Errorf("-tokens is required")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 64*1024)
	for sc.Scan() {
		if t := strings.TrimSpace(sc.Text()); t != "" {
			out = append(out, t)
		}
	}
	return out, sc.Err()
}

// drive runs the workers until the time is up and returns every result.
func drive(base, mode, tenant string, toks []string, workers int, dur time.Duration) ([]result, time.Duration, error) {
	method, path := http.MethodGet, ""
	switch mode {
	case "me":
		path = "/v1/me"
	case "quota":
		path = "/v1/quota"
	case "requests":
		path = "/v1/requests"
	case "plan":
		method, path = http.MethodPost, "/v1/plan"
	case "submit":
		method, path = http.MethodPost, "/v1/requests"
	default:
		return nil, 0, fmt.Errorf("unknown -mode %q", mode)
	}
	client := &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{MaxIdleConnsPerHost: workers, MaxConnsPerHost: workers}}
	run := time.Now().UnixNano() % 1_000_000
	start := time.Now()
	deadline := start.Add(dur)
	var mu sync.Mutex
	var all []result
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			var mine []result
			for n := 0; time.Now().Before(deadline); n++ {
				var body io.Reader
				if method == http.MethodPost {
					body = bytes.NewReader([]byte(fmt.Sprintf(`{"type":"redis_namespace","tenant":%q,"env":"dev","name":"%s:load%d-%d-%d","max_memory_gb":0.001,"eviction_policy":"allkeys-lru"}`, tenant, tenant, run, w, n)))
				}
				req, _ := http.NewRequest(method, base+path, body)
				// Spread calls over all the tokens: the API limits each person to 10 a second, so one
				// worker looping on one token would measure the limiter, not the server.
				req.Header.Set("Authorization", "Bearer "+toks[(w+n*workers)%len(toks)])
				t := time.Now()
				resp, err := client.Do(req)
				r := result{lat: time.Since(t)}
				if err == nil {
					_, _ = io.Copy(io.Discard, resp.Body)
					resp.Body.Close()
					r.status = resp.StatusCode
				}
				mine = append(mine, r)
			}
			mu.Lock()
			all = append(all, mine...)
			mu.Unlock()
		}(w)
	}
	wg.Wait()
	return all, time.Since(start), nil
}

// percentile of an ascending slice, nearest rank.
func percentile(sorted []time.Duration, p float64) time.Duration {
	if len(sorted) == 0 {
		return 0
	}
	i := int(p/100*float64(len(sorted))+0.999999) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(sorted) {
		i = len(sorted) - 1
	}
	return sorted[i]
}

func summarize(mode string, workers, tokens int, res []result, elapsed time.Duration) string {
	codes := map[int]int{}
	var ok []time.Duration
	for _, r := range res {
		codes[r.status]++
		if r.status >= 200 && r.status < 300 {
			ok = append(ok, r.lat)
		}
	}
	sort.Slice(ok, func(i, j int) bool { return ok[i] < ok[j] })
	var keys []int
	for c := range codes {
		keys = append(keys, c)
	}
	sort.Ints(keys)
	var b strings.Builder
	fmt.Fprintf(&b, "mode=%s workers=%d tokens=%d duration=%s\n", mode, workers, tokens, elapsed.Round(time.Millisecond))
	fmt.Fprintf(&b, "requests=%d  throughput=%.0f/s  successful=%d (%.2f/s)\n", len(res), float64(len(res))/elapsed.Seconds(), len(ok), float64(len(ok))/elapsed.Seconds())
	fmt.Fprintf(&b, "latency of successful requests: p50=%s p95=%s p99=%s max=%s\n",
		percentile(ok, 50).Round(10*time.Microsecond), percentile(ok, 95).Round(10*time.Microsecond), percentile(ok, 99).Round(10*time.Microsecond), percentile(ok, 100).Round(10*time.Microsecond))
	b.WriteString("status codes:")
	for _, c := range keys {
		label := fmt.Sprint(c)
		if c == 0 {
			label = "failed"
		}
		fmt.Fprintf(&b, " %s=%d", label, codes[c])
	}
	b.WriteString("\n")
	return b.String()
}
