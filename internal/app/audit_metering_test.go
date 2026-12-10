package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/ziozzang/dorang/internal/store"
)

func TestFailedStreamReachesLedgerRollupAndBudget(t *testing.T) {
	for _, tc := range []struct {
		name          string
		usage         string
		known         bool
		input, output int64
	}{
		{"partial", `,"usage":{"prompt_tokens":3,"completion_tokens":2}`, true, 3, 2},
		{"absent", "", false, 0, 0},
		{"explicit zero", `,"usage":{"prompt_tokens":0,"completion_tokens":0}`, true, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "data: "+`{"id":"1","object":"chat.completion.chunk","model":"m1-upstream","choices":[{"index":0,"delta":{"content":"partial"}}]`+tc.usage+"}\n\n")
				// EOF before the terminal frame, after the first byte reached the caller.
			}))
			defer up.Close()
			cfg := strings.Replace(wiringYAML, "https://example.invalid", up.URL, 1) + `
pricing:
  rules:
    - id: usage
      class: marginal_usage
      match: {provider: p1}
      rates: {input: "1.00", output: "2.00"}
`
			a := newWiringApp(t, cfg, nil, func(o *Options) { o.Upstream = up.Client() })
			secret := issueKey(t, a, func(k *store.APIKey) {
				limit := int64(1_000_000_000)
				k.MaxBudgetNano = &limit
				k.BudgetPeriod = "monthly"
			})
			w := callWith(a, secret, http.MethodPost, "/v1/chat/completions",
				`{"model":"m1","stream":true,"max_tokens":32,"messages":[{"role":"user","content":"go"}]}`)
			if !strings.Contains(w.Body.String(), "partial") {
				t.Fatal("partial answer did not reach the caller")
			}
			wantCost := 1000*tc.input + 2000*tc.output
			stats := a.Ledger.Stats()
			if len(stats) != 1 || stats[0].Committed != wantCost {
				t.Errorf("expected one budget block charged %d nano-USD", wantCost)
			}
			if err := a.Meter.Flush(context.Background()); err != nil {
				t.Fatal(err)
			}
			rows := ledgerRows(t, a)
			if len(rows) != 1 {
				t.Fatalf("ledger has %d rows, want one client request", len(rows))
			}
			row := rows[0]
			if row.TotalTokens != 0 || row.CostNano != 0 {
				t.Fatal("failed usage mixed into answer totals")
			}
			var meta struct {
				Attempts []struct {
					Number   int    `json:"attempt"`
					Provider string `json:"provider"`
					Input    int64  `json:"input_tokens"`
					Output   int64  `json:"output_tokens"`
					Cost     *int64 `json:"cost_nano"`
					Known    bool   `json:"usage_known"`
				} `json:"failed_attempts"`
			}
			if err := json.Unmarshal([]byte(row.Metadata), &meta); err != nil {
				t.Fatal(err)
			}
			if len(meta.Attempts) != 1 {
				t.Errorf("ledger has %d failed attempts, want one", len(meta.Attempts))
			} else {
				f := meta.Attempts[0]
				if f.Number != 1 || f.Provider != "p1" || f.Known != tc.known || f.Input != tc.input || f.Output != tc.output ||
					(tc.known && (f.Cost == nil || *f.Cost != wantCost)) || (!tc.known && f.Cost != nil) {
					t.Errorf("wrong failed attempt in ledger: %+v", f)
				}
			}
			db, err := sql.Open("sqlite", a.Config().Storage.SQLite.Path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var requests, tokens, cost, failedTokens, failedCost, unknown int64
			err = db.QueryRow(`SELECT requests, total_tokens, cost_nano,
				failed_tokens, failed_cost_nano, failed_unmeasured
				FROM usage_by_model_hour WHERE model_group='m1'`).
				Scan(&requests, &tokens, &cost, &failedTokens, &failedCost, &unknown)
			if err != nil {
				t.Fatal(err)
			}
			var wantUnknown int64
			if !tc.known {
				wantUnknown = 1
			}
			if requests != 1 || tokens != 0 || cost != 0 || failedTokens != tc.input+tc.output || failedCost != wantCost || unknown != wantUnknown {
				t.Errorf("rollup requests=%d tokens=%d cost=%d failed tokens=%d cost=%d unknown=%d", requests, tokens, cost, failedTokens, failedCost, unknown)
			}
		})
	}
}

func TestFallbackKeepsFailedAttemptSeparate(t *testing.T) {
	for _, tc := range []struct {
		name         string
		secondStatus int
	}{
		{"answered", http.StatusOK},
		{"exhausted", http.StatusServiceUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if calls.Add(1) == 1 || tc.secondStatus != http.StatusOK {
					w.WriteHeader(http.StatusServiceUnavailable)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				io.WriteString(w, `{"id":"1","model":"backup","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":4,"completion_tokens":1}}`)
			}))
			defer up.Close()
			cfg := strings.Replace(wiringYAML, "https://example.invalid", up.URL, 1)
			cfg = strings.Replace(cfg, "always_full_headers: true", "always_full_headers: false", 1)
			cfg = strings.Replace(cfg, "    deployments:", "    strategy: [priority]\n    deployments:", 1)
			cfg += "      - {provider: p1, upstream_model: backup, priority: 1, credentials: [c1]}\n"
			a := newWiringApp(t, cfg, nil, func(o *Options) { o.Upstream = up.Client() })
			secret := issueKey(t, a, nil)
			w := callWith(a, secret, http.MethodPost, "/v1/chat/completions", `{"model":"m1","messages":[{"role":"user","content":"go"}]}`)
			if calls.Load() != 2 {
				t.Fatalf("got %d upstream calls, want two", calls.Load())
			}
			if w.Header().Get("X-Dorang-Attempt") != "2" || w.Header().Get("X-Dorang-Provider") != "" {
				t.Error("expected only non-sensitive fallback signal")
			}
			if err := a.Meter.Flush(context.Background()); err != nil {
				t.Fatal(err)
			}
			rows := ledgerRows(t, a)
			if len(rows) != 1 {
				t.Fatalf("got %d ledger rows, want one", len(rows))
			}
			var meta struct {
				Attempts []struct {
					Number int    `json:"attempt"`
					Model  string `json:"upstream_model"`
					Known  bool   `json:"usage_known"`
				} `json:"failed_attempts"`
			}
			if err := json.Unmarshal([]byte(rows[0].Metadata), &meta); err != nil {
				t.Fatal(err)
			}
			wantFailed := 2
			var wantTokens int64
			if tc.secondStatus == http.StatusOK {
				wantFailed = 1
				wantTokens = 5
			}
			if w.Code != tc.secondStatus || rows[0].TotalTokens != wantTokens || len(meta.Attempts) != wantFailed {
				t.Fatalf("response=%d answer tokens=%d failed attempts=%+v", w.Code, rows[0].TotalTokens, meta.Attempts)
			}
			if meta.Attempts[0].Number != 1 || meta.Attempts[0].Model != "m1-upstream" || meta.Attempts[0].Known {
				t.Errorf("wrong first attempt %+v", meta.Attempts[0])
			}
		})
	}
}
