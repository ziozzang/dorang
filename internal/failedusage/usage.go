// Package failedusage describes upstream work incurred by unsuccessful routing hops.
package failedusage

// Attempt contains only routing identifiers and measurements. CostNano is nil
// when no price could be settled. UsageKnown includes explicitly reported zero.
type Attempt struct {
	Number     int    `json:"attempt"`
	Provider   string `json:"provider"`
	Deployment string `json:"deployment"`
	Model      string `json:"upstream_model"`
	UsageKnown bool   `json:"usage_known"`
	Input      int64  `json:"input_tokens"`
	Output     int64  `json:"output_tokens"`
	CacheRead  int64  `json:"cache_read_tokens,omitempty"`
	CacheWrite int64  `json:"cache_write_tokens,omitempty"`
	Reasoning  int64  `json:"reasoning_tokens,omitempty"`
	CostNano   *int64 `json:"cost_nano"`
}

// Totals are additive across attempts, requests and time buckets. Unmeasured
// counts hops without usage. Unpriced counts measured hops without a price.
type Totals struct {
	Attempts, Unmeasured, Unpriced, Tokens, CostNano int64
}

func (t *Totals) Add(other Totals) {
	t.Attempts += other.Attempts
	t.Unmeasured += other.Unmeasured
	t.Unpriced += other.Unpriced
	t.Tokens += other.Tokens
	t.CostNano += other.CostNano
}

func Sum(attempts []Attempt) (t Totals) {
	for _, a := range attempts {
		t.Attempts++
		t.Tokens += a.Input + a.Output
		switch {
		case !a.UsageKnown:
			t.Unmeasured++
		case a.CostNano == nil:
			t.Unpriced++
		default:
			t.CostNano += *a.CostNano
		}
	}
	return t
}
