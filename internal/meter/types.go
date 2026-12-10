package meter

import (
	"cmp"
	"time"

	"github.com/ziozzang/dorang/internal/failedusage"
)

// OverflowSentinel is the value every dimension of the fold-to key carries
// when a shard has run out of cardinality budget. It is deliberately ugly and
// deliberately not a valid identifier: a rollup row containing it means
// "resolution was lost here", and Stats.OverflowFolds says how much.
const OverflowSentinel = "__overflow__"

// StatusClass folds an HTTP status into the small fixed set the rollup key
// carries. Carrying the class rather than the code is one of the two things
// that keep the numeric key fixed-cardinality (DESIGN 12.1); the other is that
// the key has no free-form dimension at all.
type StatusClass uint8

const (
	// StatusUnknown is a request with no status: it never reached a decision.
	StatusUnknown StatusClass = iota
	Status2xx
	Status3xx
	Status4xx
	Status5xx
	// StatusCanceled is a client disconnect or a canceled context. It is not
	// an upstream failure and is counted apart from 4xx and 5xx.
	StatusCanceled
	numStatusClasses
)

var statusClassNames = [numStatusClasses]string{
	StatusUnknown:  "unknown",
	Status2xx:      "2xx",
	Status3xx:      "3xx",
	Status4xx:      "4xx",
	Status5xx:      "5xx",
	StatusCanceled: "canceled",
}

func (s StatusClass) String() string {
	if int(s) < len(statusClassNames) {
		return statusClassNames[s]
	}
	return "unknown"
}

// ClassifyStatus folds an HTTP status code into a StatusClass. A code below
// 200 (including zero) is StatusUnknown.
func ClassifyStatus(code int) StatusClass {
	switch {
	case code >= 500:
		return Status5xx
	case code >= 400:
		return Status4xx
	case code >= 300:
		return Status3xx
	case code >= 200:
		return Status2xx
	}
	return StatusUnknown
}

// Key is the fixed-cardinality rollup key of DESIGN 12.1. Every field is an
// identifier drawn from configuration or from a bounded enumeration; none of
// them is caller-controlled free text, which is what makes the accumulator
// boundable at all.
type Key struct {
	APIKeyID     string
	TeamID       string
	ModelGroup   string
	Provider     string
	CredentialID string
	Endpoint     string
	StatusClass  StatusClass
}

// IsOverflow reports whether k is the fold-to key.
func (k Key) IsOverflow() bool { return k.APIKeyID == OverflowSentinel }

func overflowKey() Key {
	return Key{
		APIKeyID:     OverflowSentinel,
		TeamID:       OverflowSentinel,
		ModelGroup:   OverflowSentinel,
		Provider:     OverflowSentinel,
		CredentialID: OverflowSentinel,
		Endpoint:     OverflowSentinel,
		StatusClass:  StatusUnknown,
	}
}

// CompareKey orders keys so that flushed buckets reach the sink in a stable
// order. Ordering is not semantically required; it makes writes predictable
// and tests deterministic.
func CompareKey(a, b Key) int {
	if c := cmp.Compare(a.APIKeyID, b.APIKeyID); c != 0 {
		return c
	}
	if c := cmp.Compare(a.TeamID, b.TeamID); c != 0 {
		return c
	}
	if c := cmp.Compare(a.ModelGroup, b.ModelGroup); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Provider, b.Provider); c != 0 {
		return c
	}
	if c := cmp.Compare(a.CredentialID, b.CredentialID); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Endpoint, b.Endpoint); c != 0 {
		return c
	}
	return cmp.Compare(a.StatusClass, b.StatusClass)
}

// Tokens is the token breakdown carried by both paths.
//
// Input is INCLUSIVE: it is the whole prompt count, and CacheRead and
// CacheWrite are the parts of it that were served from and written to cache.
// Output is inclusive too, and Reasoning is the part of it that was reasoning.
// That is the same convention [canonical.Usage] carries, because these numbers
// are copied straight across from it — see internal/backend/gemini.go's
// normalization, which keeps "OutputTokens >= ReasoningTokens and cost never
// adds them twice".
type Tokens struct {
	Input     int64
	Output    int64
	CacheRead int64
	// CacheWrite is cache-creation input, priced separately from CacheRead
	// by every provider that offers it.
	CacheWrite int64
	Reasoning  int64
}

// Total is the request's total token count: input plus output, and NOT a sum of
// every field.
//
// The breakdown fields are subsets, not addends. Summing all five double-counts
// the cached prefix and the reasoning tokens, and it did: the ledger recorded
// 128 for a request whose own response body said `"total_tokens": 120`, and a
// live session's rollup read 30,929 against 30,355 on the wire. An operator
// reconciling dorang's ledger against the answers dorang gave found neither
// number reproducible from the other.
//
// This is deliberately the same function as canonical.Usage.TotalTokens — one
// definition of "total tokens" in the binary, on the side the client was told.
// TestLedgerTotalTokensEqualsTheAnswerTheClientGot in cmd/dorang asserts the
// equality against a real response body rather than against this function.
func (t Tokens) Total() int64 {
	return t.Input + t.Output
}

// IsZero reports whether no token was counted.
func (t Tokens) IsZero() bool { return t == Tokens{} }

func (t *Tokens) add(o Tokens) {
	t.Input += o.Input
	t.Output += o.Output
	t.CacheRead += o.CacheRead
	t.CacheWrite += o.CacheWrite
	t.Reasoning += o.Reasoning
}

// TraceInfo is the droppable half of an Event: the per-request payload that
// becomes a row in request_traces. It is separate from the numeric fields
// because it is variable-length and therefore not boundable, which is exactly
// why it may be dropped and the numeric half may not.
//
// A zero RequestID means "no trace payload"; the numeric half is still
// recorded. Excerpt is copied into the meter's own storage on Record, so the
// caller may reuse its buffer immediately.
type TraceInfo struct {
	FailedMetadata string
	RequestID      string
	TraceID        string
	SpanID         string
	ParentSpanID   string

	// UpstreamModel is the provider-side name actually sent, which may differ
	// from ModelGroup after aliasing (DESIGN 7.2).
	UpstreamModel string

	// DeploymentID is WHICH deployment of the model group served the request.
	//
	// It is on the trace path rather than in [Key] for the same reason UserID
	// is: the ledger has a deployment_id column and §9.4's rollups are keyed by
	// key, model and team. It is the value x-dorang-deployment carries, and the
	// column held nothing at all while the header held it — the worst of the
	// two arrangements, since an operator who checks the header believes it was
	// recorded.
	DeploymentID string

	// Streamed reports that the client was answered with an event stream. The
	// ledger has a streamed column; nothing filled it, so every row said false
	// including rows for turns whose bodies were SSE.
	Streamed bool

	// Excerpt is the message content excerpt. It is truncated to
	// Config.ExcerptChars runes and subject to Config.ExcerptMode; under
	// ExcerptHash only its digest is kept, under ExcerptNone nothing is.
	Excerpt string

	// Latency breakdown of DESIGN 12.2. Latency and TTFT live on Event
	// because they are also numeric-path values; these are trace-only.
	QueueWait       time.Duration
	RouteTime       time.Duration
	CapacityWait    time.Duration
	UpstreamConnect time.Duration

	Retries        int
	FallbackReason string
	ErrorMessage   string
}

// Event is one completed request, handed to Record on the hot path. It is
// passed by value and copied into the accumulator; Record retains no pointer
// into the caller's memory.
type Event struct {
	Failed failedusage.Totals
	// Time is when the request completed. Zero means "now" and costs a clock
	// read; supplying it is cheaper and more accurate.
	Time time.Time

	APIKeyID string
	// SecretID names which of the key's secrets authenticated (DESIGN §11.2c).
	// Like UserID it is carried on the trace path only: it belongs in the
	// ledger, and adding it to [Key] would multiply rollup cardinality across a
	// rotation for a materialization nothing queries by secret.
	SecretID string
	// UserID is the owning user. It is carried on the trace path only: the
	// ledger has a user_id column (DESIGN §9.2) and an index on it, while
	// §9.4's rollups are keyed by key, model and team. Adding it to [Key] would
	// multiply rollup cardinality for a materialization nothing queries.
	UserID       string
	TeamID       string
	ModelGroup   string
	Provider     string
	CredentialID string
	Endpoint     string

	// Status is the HTTP status returned to the client, folded to a
	// StatusClass for the key. Canceled takes precedence over Status.
	Status   int
	Canceled bool
	// Error forces the event to count as an error even on a 2xx status, for
	// failures that were recovered before the client saw them.
	Error bool

	Tokens   Tokens
	CostNano int64
	// MarginalCostNano and SubscriptionCostNano are CostNano's decomposition by
	// pricing class (DESIGN §8.1): what this request's own usage cost, and what
	// share of a flat plan's period cost it carried. They are carried beside the
	// total rather than derived from it because neither can be computed from the
	// other, and because §8.1 requires them to be separate fields — "never
	// conflated".
	//
	// They existed as columns in the ledger, were read by /spend/logs, and had
	// no producer: this boundary carried one CostNano, so internal/app wrote the
	// whole cost to `marginal_cost_nano` and `subscription_cost_nano` was zero on
	// every row of every deployment. Unobservable until a configuration declared
	// a plan, which no configuration in the parity suite did.
	//
	// They need not sum to CostNano. An `adjustment` rule is a third class and
	// applies on top of both (§8.1: cost = marginal + subscription, then
	// adjustments in order), so the difference is the net adjustment.
	MarginalCostNano     int64
	SubscriptionCostNano int64
	// NotionalCostNano is what this request would have cost at list rate
	// (DESIGN §8.5). NotionalKnown says the pricing engine produced that
	// figure; NotionalMissing says it ran and had no notional_rate rule to
	// produce one.
	//
	// Three states in two flags, and the third is the reason there are two:
	//
	//   known    — the figure is real, zero included.
	//   missing  — there is no figure. §8.5 rule 5: reported as missing, never
	//              as zero, because a subscription with no notional rule would
	//              otherwise look infinitely efficient — the most flattering
	//              possible reading and the one least likely to be questioned.
	//   neither  — the request never reached pricing: refused before dispatch,
	//              or a gateway with no price catalog at all. It has no list
	//              rate because it has no usage, and counting that as missing
	//              would make every window containing a single 4xx report its
	//              whole notional total unavailable.
	//
	// They are never both true.
	NotionalCostNano int64
	NotionalKnown    bool
	NotionalMissing  bool
	// UtilMultiplierPPM, UtilPPM and UtilSource are the disclosure of a price
	// that MOVED (DESIGN §8.6): the factor a utilization-priced rule applied to
	// this request's rate, in parts per million, the backend occupancy it was
	// computed from, and where that reading came from.
	//
	// They travel to the ledger for the reason the response headers publish the
	// same three values: a caller cannot predict a price that varies, so the row
	// has to carry enough to re-derive it. Without UtilSource the other two are
	// not enough — a factor of 1.000000 is what an idle backend and an
	// UNOBSERVED backend both produce, and VLLM.md §3.1 exists because those two
	// are indistinguishable from their numbers alone.
	//
	// All three are zero and empty on an ordinary rate card, and are stored as
	// SQL NULL there rather than as a 1.000000 nobody applied.
	UtilMultiplierPPM int64
	UtilPPM           int64
	UtilSource        string
	// ReportedCostNano is what the upstream stated the request cost and
	// ReportedCost whether it stated one. Stored as SQL NULL when it did not:
	// a vendor that said "free" and one that said nothing are different rows.
	ReportedCostNano int64
	ReportedCost     bool
	Latency          time.Duration
	TTFT             time.Duration

	Trace TraceInfo
}

// key derives the fixed-cardinality rollup key from the event.
func (e *Event) key() Key {
	sc := ClassifyStatus(e.Status)
	if e.Canceled {
		sc = StatusCanceled
	}
	return Key{
		APIKeyID:     e.APIKeyID,
		TeamID:       e.TeamID,
		ModelGroup:   e.ModelGroup,
		Provider:     e.Provider,
		CredentialID: e.CredentialID,
		Endpoint:     e.Endpoint,
		StatusClass:  sc,
	}
}

func (e *Event) isError() bool { return e.Error || e.Status >= 400 }

// Bucket is one merged rollup row: a Key, the UTC hour it belongs to, and the
// counters accumulated for it. It is the unit Sink.WriteRollups accepts, and
// it maps onto the purpose-built materializations of DESIGN 9.4 without the
// writer having to re-aggregate.
type Bucket struct {
	Failed failedusage.Totals
	Key
	// HourStart is the beginning of the UTC hour this bucket covers. The hour
	// is part of the accumulator key, not derived at flush time, so a flush
	// window straddling an hour boundary still attributes exactly.
	HourStart time.Time

	Requests int64
	Errors   int64
	Tokens   Tokens
	CostNano int64
	// MarginalCostNano and SubscriptionCostNano decompose CostNano by pricing
	// class. See [Event].
	MarginalCostNano     int64
	SubscriptionCostNano int64
	// NotionalCostNano is the list-rate sum over this bucket's requests,
	// NotionalRequests how many contributed to it, and NotionalMissingCount how
	// many reached pricing with no notional rule (see [Event]).
	//
	// Counts rather than flags, because a bucket is many requests and "known"
	// is not a property that survives being ORed. A sum over a bucket where one
	// request had no list rate is an UNDERSTATEMENT, and §8.5 rule 5 forbids
	// presenting one as a total — so the reader compares the counts and reports
	// unavailable rather than a number that is too small by an unknown amount.
	// Summing keeps that answer associative across merges and across nodes,
	// which a boolean would not.
	NotionalCostNano     int64
	NotionalRequests     int64
	NotionalMissingCount int64

	// LatencySum and TTFTSum are sums, not averages; the store divides by
	// Requests and TTFTCount respectively. Summing keeps merges associative.
	LatencySum time.Duration
	TTFTSum    time.Duration
	// TTFTCount is the number of requests that reported a TTFT, which is
	// fewer than Requests for non-streaming calls.
	TTFTCount int64
}

func (b *Bucket) addCounters(c *counters) {
	b.Failed.Add(c.failed)
	b.Requests += c.requests
	b.Errors += c.errors
	b.Tokens.add(c.tokens)
	b.CostNano += c.costNano
	b.MarginalCostNano += c.marginalNano
	b.SubscriptionCostNano += c.subscriptionNano
	b.NotionalCostNano += c.notionalNano
	b.NotionalRequests += c.notionalRequests
	b.NotionalMissingCount += c.notionalMissing
	b.LatencySum += time.Duration(c.latencySum)
	b.TTFTSum += time.Duration(c.ttftSum)
	b.TTFTCount += c.ttftCount
}

func (b *Bucket) addBucket(o *Bucket) {
	b.Failed.Add(o.Failed)
	b.Requests += o.Requests
	b.Errors += o.Errors
	b.Tokens.add(o.Tokens)
	b.CostNano += o.CostNano
	b.MarginalCostNano += o.MarginalCostNano
	b.SubscriptionCostNano += o.SubscriptionCostNano
	b.NotionalCostNano += o.NotionalCostNano
	b.NotionalRequests += o.NotionalRequests
	b.NotionalMissingCount += o.NotionalMissingCount
	b.LatencySum += o.LatencySum
	b.TTFTSum += o.TTFTSum
	b.TTFTCount += o.TTFTCount
}

// Trace is one per-request trace payload as it reaches the sink. It carries
// the dimensions too, so the ledger writer does not have to join against a
// rollup to know what the request was.
type Trace struct {
	FailedMetadata string
	Failed         failedusage.Totals
	RequestID      string
	TraceID        string
	SpanID         string
	ParentSpanID   string
	Time           time.Time

	APIKeyID string
	// SecretID names WHICH of the key's secrets authenticated the request
	// (DESIGN §11.2c). During a rotation's grace period a key has two, both
	// authenticate, and the whole value of the grace period is that an operator
	// can see whether the client actually rolled BEFORE the window closes
	// rather than finding out when it shuts. The key id alone cannot say that.
	SecretID      string
	UserID        string
	TeamID        string
	ModelGroup    string
	Provider      string
	CredentialID  string
	Endpoint      string
	UpstreamModel string
	// DeploymentID is which deployment served the request — the value
	// x-dorang-deployment carries on the response.
	DeploymentID string

	Status int
	// Streamed reports that the client was answered with an event stream.
	Streamed bool

	// Excerpt is the truncated message excerpt, or under ExcerptHash the hex
	// SHA-256 of it prefixed with "sha256:", or empty under ExcerptNone.
	Excerpt string

	Latency         time.Duration
	TTFT            time.Duration
	QueueWait       time.Duration
	RouteTime       time.Duration
	CapacityWait    time.Duration
	UpstreamConnect time.Duration

	Tokens   Tokens
	CostNano int64
	// MarginalCostNano and SubscriptionCostNano are the ledger row's cost
	// decomposition. See [Event] for why they travel beside the total.
	MarginalCostNano     int64
	SubscriptionCostNano int64
	// NotionalCostNano is the row's list-rate equivalent and NotionalKnown says
	// whether it means anything (DESIGN §8.5). Per row the answer IS a boolean,
	// which is why the ledger keeps a flag where the rollups keep a count.
	NotionalCostNano int64
	NotionalKnown    bool
	// The utilization disclosure. See [Event] for what each one is.
	UtilMultiplierPPM int64
	UtilPPM           int64
	UtilSource        string
	// The upstream's stated cost. See [Event].
	ReportedCostNano int64
	ReportedCost     bool

	Retries        int
	FallbackReason string
	ErrorMessage   string
}

// Reason says why the meter is degraded. It is reported through Degraded and
// Stats so that metering_degraded (DESIGN 12.3) has a cause attached rather
// than being a bare boolean.
type Reason uint8

const (
	// ReasonNone means not degraded.
	ReasonNone Reason = iota
	// ReasonQueueFull means the in-memory trace ring was full when a trace
	// arrived: the drainer could not keep up, or the spool behind it is full.
	ReasonQueueFull
	// ReasonSpoolFull means the durable spool hit its size cap. The sink has
	// been unable to accept traces for long enough to fill the disk budget.
	ReasonSpoolFull
	// ReasonSpoolError means the spool could not be read or written. Traces
	// are being dropped because durability itself failed.
	ReasonSpoolError
	// ReasonSinkError means the sink rejected a write. Traces are still
	// durable in the spool; this is a warning, not a loss.
	ReasonSinkError
	// ReasonClosed means an event was handed to a meter that had already been
	// closed, and was refused.
	//
	// It is a degradation and not a programming error, because the window it
	// describes is a real one that a correct caller can land in: shutdown, where
	// the drain is racing the meter's own close. Before this existed, such an
	// event was counted as recorded, written into an accumulator nothing would
	// flush again, and lost — the numeric path's "no drop at all" quietly
	// stopped being true at exactly the moment nobody was looking. A refusal
	// that raises this is a refusal an operator can see.
	ReasonClosed
	numReasons
)

var reasonNames = [numReasons]string{
	ReasonNone:       "none",
	ReasonQueueFull:  "trace_queue_full",
	ReasonSpoolFull:  "spool_full",
	ReasonSpoolError: "spool_error",
	ReasonSinkError:  "sink_error",
	ReasonClosed:     "meter_closed",
}

func (r Reason) String() string {
	if int(r) < len(reasonNames) {
		return reasonNames[r]
	}
	return "unknown"
}

// Stats is a point-in-time snapshot of the meter's own accounting. Everything
// that can be lost is counted here, which is what "the drop is visible" means
// in practice.
type Stats struct {
	// Recorded is the number of events accepted by the numeric path. It is
	// exact: the numeric path has no drop while the meter is open, and an event
	// handed to a closed one is counted in RecordsRefusedClosed rather than
	// here.
	Recorded int64

	// RecordsRefusedClosed is the number of events refused because [Meter.Close]
	// had already run. Any non-zero value raises Degraded with ReasonClosed.
	//
	// It is a failure counter and not a policy one. There is no configuration
	// under which losing a completed request's cost is correct, so it reaches
	// the same signal a dropped trace does — the whole reason it exists is that
	// the alternative, which is what shipped, was to count the event as recorded
	// and let it vanish.
	RecordsRefusedClosed int64

	// TracesRecorded is the number of events that carried a trace payload and
	// survived sampling and the byte budget.
	TracesRecorded int64
	// TracesSampledOut and TracesBudgetDropped are policy exclusions, not
	// failures, and do not raise Degraded.
	TracesSampledOut    int64
	TracesBudgetDropped int64

	// TracesDroppedQueue and TracesDroppedSpool are failures. Their sum is
	// TracesDropped, and any non-zero increment raises Degraded.
	TracesDroppedQueue int64
	TracesDroppedSpool int64
	TracesDropped      int64

	// TracesSpooled is the number of traces written to durable storage;
	// TracesFlushed the number the sink has accepted.
	TracesSpooled int64
	TracesFlushed int64

	// BucketsFlushed is the number of rollup buckets the sink has accepted.
	BucketsFlushed int64
	// PendingBuckets is the carry-over held because the sink refused a write.
	PendingBuckets int64
	// PendingFolds counts carry-over buckets folded into overflow because the
	// carry-over itself hit its cap.
	PendingFolds int64

	// OverflowFolds is the number of events folded into OverflowSentinel
	// because a shard was at its cardinality cap.
	OverflowFolds int64

	// QueueDepth, SpoolDepth and SpoolBytes are the trace path's backlog.
	QueueDepth int64
	SpoolDepth int64
	SpoolBytes int64

	// FlushErrors counts failed sink writes on either path.
	FlushErrors int64
	// ShardCollisions counts Record calls whose affinity hint landed on a
	// shard that was already held. A high ratio means the hint is degenerate
	// on this platform, not that anything is wrong.
	ShardCollisions int64

	Shards int

	Degraded bool
	Reason   Reason
}
