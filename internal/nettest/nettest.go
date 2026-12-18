// Package nettest measures a path to a peer: how much is lost and, more
// usefully, whether failures come as sparse drops or as contiguous blackouts.
// The two have different causes, so the result keeps both.
package nettest

import (
	"context"
	"sort"
	"sync"
	"time"

	raav1 "github.com/thinkingl/remote_anything_anywhere/internal/proto/raav1"
	"github.com/thinkingl/remote_anything_anywhere/internal/transport"
	"github.com/thinkingl/remote_anything_anywhere/internal/wire"
)

// Options controls one run.
type Options struct {
	Interval time.Duration
	Timeout  time.Duration
	Duration time.Duration
	Count    int
}

// Probe is one measurement.
type Probe struct {
	Seq  int64         `json:"seq"`
	At   time.Time     `json:"at"`
	RTT  time.Duration `json:"rtt_ns"`
	OK   bool          `json:"ok"`
	Kind string        `json:"kind,omitempty"` // "", "link", "timeout", "bad"
	Err  string        `json:"err,omitempty"`
}

// Outage is a contiguous run of failures long enough to be a blackout rather
// than ordinary loss.
type Outage struct {
	From     time.Time     `json:"from"`
	To       time.Time     `json:"to"`
	Duration time.Duration `json:"duration_ns"`
	Probes   int           `json:"probes"`
	Kind     string        `json:"kind"` // link | loss
}

// Result is the full outcome of a run.
type Result struct {
	Probes     []Probe       `json:"probes"`
	Reconnects int           `json:"reconnects"`
	Sent       int           `json:"sent"`
	Received   int           `json:"received"`
	Loss       float64       `json:"loss_pct"`
	LinkFail   int           `json:"link_fail"`
	Timeout    int           `json:"timeout"`
	Bad        int           `json:"bad"`
	Min        time.Duration `json:"min_ns"`
	Avg        time.Duration `json:"avg_ns"`
	P50        time.Duration `json:"p50_ns"`
	P95        time.Duration `json:"p95_ns"`
	Max        time.Duration `json:"max_ns"`
	Outages    []Outage      `json:"outages"`
	Finished   time.Time     `json:"finished"`
	// Error is set when the run could not be started at all (for example the
	// executor could not be reached). Empty for a normal run.
	Error string `json:"error,omitempty"`
}

// Dial opens the link a probe runs on. Implementations may dial directly or
// through a relay; the caller does not care.
type DialFunc func(ctx context.Context) (transport.Link, error)

// Run performs the probes until the duration or count is reached.
//
// res is a named return on purpose: analyze runs in a defer, and a plain
// return would copy the struct before the summary fields were filled in.
func Run(ctx context.Context, opts Options, dial DialFunc) (res Result) {
	if opts.Interval <= 0 {
		opts.Interval = 500 * time.Millisecond
	}
	if opts.Timeout <= 0 {
		opts.Timeout = 2 * time.Second
	}
	if opts.Duration <= 0 && opts.Count <= 0 {
		opts.Duration = 60 * time.Second
	}

	res = Result{Probes: []Probe{}, Outages: []Outage{}}
	var link transport.Link
	start := time.Now()
	defer func() {
		if link != nil {
			link.Close()
		}
		res.Finished = time.Now()
		analyze(&res, opts.Interval)
	}()

	for i := 0; ; i++ {
		if ctx.Err() != nil {
			break
		}
		if opts.Count > 0 && i >= opts.Count {
			break
		}
		if opts.Duration > 0 && time.Since(start) >= opts.Duration {
			break
		}
		if wait := time.Until(start.Add(time.Duration(i) * opts.Interval)); wait > 0 {
			select {
			case <-time.After(wait):
			case <-ctx.Done():
			}
			if ctx.Err() != nil {
				break
			}
		}
		seq := int64(i + 1)
		at := time.Now()
		if link == nil {
			l, err := dial(ctx)
			if err != nil {
				res.Probes = append(res.Probes, Probe{Seq: seq, At: at, Kind: "link", Err: err.Error()})
				continue
			}
			link = l
			res.Reconnects++
		}
		stream, err := link.OpenStream(ctx)
		if err != nil {
			link.Close()
			link = nil
			res.Probes = append(res.Probes, Probe{Seq: seq, At: at, Kind: "link", Err: err.Error()})
			continue
		}
		_ = stream.SetDeadline(time.Now().Add(opts.Timeout))
		if err := wire.WriteFrame(stream, &raav1.StreamOpen{
			Kind: &raav1.StreamOpen_Ping{Ping: &raav1.Ping{Seq: seq, SentNs: at.UnixNano()}},
		}); err != nil {
			stream.Close()
			link.Close()
			link = nil
			res.Probes = append(res.Probes, Probe{Seq: seq, At: at, Kind: "link", Err: err.Error()})
			continue
		}
		var pong raav1.Pong
		rerr := wire.ReadFrame(stream, &pong)
		stream.Close()
		if rerr != nil {
			res.Probes = append(res.Probes, Probe{Seq: seq, At: at, Kind: "timeout", Err: rerr.Error()})
			continue
		}
		if pong.GetSeq() != seq {
			res.Probes = append(res.Probes, Probe{Seq: seq, At: at, Kind: "bad", Err: "sequence mismatch"})
			continue
		}
		res.Probes = append(res.Probes, Probe{Seq: seq, At: at, RTT: time.Since(at), OK: true})
	}
	return res
}

// analyze fills the summary fields from the probes.
func analyze(res *Result, interval time.Duration) {
	var rtts []time.Duration
	for _, p := range res.Probes {
		res.Sent++
		switch {
		case p.OK:
			res.Received++
			rtts = append(rtts, p.RTT)
		case p.Kind == "link":
			res.LinkFail++
		case p.Kind == "timeout":
			res.Timeout++
		default:
			res.Bad++
		}
	}
	if res.Sent > 0 {
		res.Loss = float64(res.Sent-res.Received) * 100 / float64(res.Sent)
	}
	if len(rtts) > 0 {
		sort.Slice(rtts, func(i, j int) bool { return rtts[i] < rtts[j] })
		var sum time.Duration
		for _, d := range rtts {
			sum += d
		}
		res.Min, res.Max = rtts[0], rtts[len(rtts)-1]
		res.Avg = sum / time.Duration(len(rtts))
		res.P50 = rtts[len(rtts)/2]
		res.P95 = rtts[len(rtts)*95/100]
	}

	// Contiguous failure runs of at least two intervals are blackouts;
	// shorter ones are ordinary loss.
	minGap := interval * 2
	runStart := -1
	runLink, runTimeout := 0, 0
	flush := func(end int) {
		if runStart < 0 {
			return
		}
		from, to := res.Probes[runStart].At, res.Probes[end].At
		if to.Sub(from) >= minGap {
			kind := "loss"
			if runLink > runTimeout {
				kind = "link"
			}
			res.Outages = append(res.Outages, Outage{
				From: from, To: to, Duration: to.Sub(from), Probes: end - runStart + 1, Kind: kind,
			})
		}
		runStart, runLink, runTimeout = -1, 0, 0
	}
	for i, p := range res.Probes {
		if p.OK {
			flush(i - 1)
			continue
		}
		if runStart < 0 {
			runStart = i
		}
		if p.Kind == "link" {
			runLink++
		} else {
			runTimeout++
		}
	}
	flush(len(res.Probes) - 1)
}

// Runner tracks ping runs started from the console so a request can return
// immediately and the page can poll for the outcome.
type Runner struct {
	mu   sync.Mutex
	runs map[string]*run
	seq  int
}

type run struct {
	mu       sync.Mutex
	state    string // running | done
	result   Result
	started  time.Time
	finished time.Time
}

// Start launches a run and returns its id.
func (r *Runner) Start(opts Options, dial DialFunc) string {
	return r.StartFunc(func(ctx context.Context) Result { return Run(ctx, opts, dial) })
}

// StartFunc launches any run: the work decides its own outcome. Used for
// tests executed by another node, where this node only sends the command and
// waits for the result.
func (r *Runner) StartFunc(fn func(ctx context.Context) Result) string {
	r.mu.Lock()
	if r.runs == nil {
		r.runs = map[string]*run{}
	}
	r.seq++
	id := "ping-" + time.Now().Format("150405") + "-" + itoa(r.seq)
	rn := &run{state: "running", started: time.Now()}
	r.runs[id] = rn
	r.mu.Unlock()

	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
		defer cancel()
		res := fn(ctx)
		rn.mu.Lock()
		rn.result = res
		rn.state = "done"
		rn.finished = time.Now()
		rn.mu.Unlock()
	}()
	return id
}

// Get returns the run's state and, when finished, its result.
func (r *Runner) Get(id string) (state string, result Result, ok bool) {
	r.mu.Lock()
	rn, exists := r.runs[id]
	r.mu.Unlock()
	if !exists {
		return "", Result{}, false
	}
	rn.mu.Lock()
	defer rn.mu.Unlock()
	return rn.state, rn.result, true
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [8]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
