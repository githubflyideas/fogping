package main

import (
	"net/http"
	"sort"
	"strconv"
	"time"
)

// Status is the one word the dashboard shows for a target. It answers "is this
// link bad right now?", so it looks at the last few rounds, not the window.
//
//	down    the latest measured round got no reply at all
//	loss    each of the last 3 measured rounds lost packets
//	jitter  latency or jitter of the last 3 rounds sits far above this
//	        target's own last 4 hours (robust z-score, as for bursts)
//	ok      none of the above
//	nodata  nothing measured yet (or every recent round failed to probe)
//
// Worst first: the dashboard sorts by this order.
const (
	statusDown   = "down"
	statusLoss   = "loss"
	statusJitter = "jitter"
	statusOK     = "ok"
	statusNoData = "nodata"
)

var statusRank = map[string]int{statusDown: 0, statusLoss: 1, statusJitter: 2, statusOK: 3, statusNoData: 4}

const (
	statusTail     = 3  // rounds that make "now"
	statusBaseline = 30 // rounds of history before latency can be judged
	// A link a fraction of a millisecond above a perfectly flat baseline is not
	// degraded, however large its z-score.
	jitterFloorMs = 1.0
)

// targetStatus classifies a target from its recent rounds, oldest first.
func targetStatus(rec []Round) string {
	var m []Round
	for _, r := range rec {
		if r.S > 0 {
			m = append(m, r)
		}
	}
	if len(m) == 0 {
		return statusNoData
	}
	if m[len(m)-1].R == 0 {
		return statusDown
	}
	if len(m) >= statusTail {
		lossy := true
		for _, r := range m[len(m)-statusTail:] {
			if r.R >= r.S {
				lossy = false
			}
		}
		if lossy {
			return statusLoss
		}
	}
	if len(m) > statusTail {
		base, tail := m[:len(m)-statusTail], m[len(m)-statusTail:]
		if degraded(base, tail, roundP95) || degraded(base, tail, roundJitter) {
			return statusJitter
		}
	}
	return statusOK
}

// degraded compares the median of the tail's per-round metric with the
// baseline's distribution of the same metric.
func degraded(base, tail []Round, metric func([]float64) (float64, bool)) bool {
	var hist, now []float64
	for _, r := range base {
		if v, ok := metric(r.MS); ok {
			hist = append(hist, v)
		}
	}
	for _, r := range tail {
		if v, ok := metric(r.MS); ok {
			now = append(now, v)
		}
	}
	if len(hist) < statusBaseline || len(now) == 0 {
		return false
	}
	cur, med := median(now), median(hist)
	if cur-med < jitterFloorMs {
		return false
	}
	z := robustZ(cur, hist)
	if z < 0 { // flat baseline (MAD 0): fall back to a plain ratio
		return cur >= 1.5*med && cur-med >= 5
	}
	return z >= burstZ
}

func roundP95(ms []float64) (float64, bool) {
	if len(ms) == 0 {
		return 0, false
	}
	s := append([]float64(nil), ms...)
	sort.Float64s(s)
	return pct(s, 95), true
}

// Summary is GET /api/summary: every target's status and the numbers of the
// dashboard row, in one call, so a page with a hundred targets does not ask a
// hundred times.
type Summary struct {
	Window  int64          `json:"window"` // seconds
	Counts  map[string]int `json:"counts"` // per status
	Targets []summaryItem  `json:"targets"`
}

type summaryItem struct {
	ID          int64  `json:"id"`
	UID         string `json:"uid"`
	Name        string `json:"name"`
	Group       string `json:"group,omitempty"`
	Type        string `json:"type"`
	Addr        string `json:"addr"`
	IntervalSec int    `json:"interval_sec,omitempty"`
	Pace        string `json:"pace,omitempty"`
	Status      string `json:"status"`
	ProbeError  string `json:"probe_error,omitempty"`
	CertExpires int64  `json:"cert_expires,omitempty"`
	// HTTPPhases is the latest HTTP round's phase breakdown, when the
	// target is HTTP and has been measured.
	HTTPPhases *HTTPPhases `json:"http_phases,omitempty"`
	// Over the window. Absent (null) when nothing was measured in it.
	P50     *float64 `json:"p50"`
	P95     *float64 `json:"p95"`
	Jitter  *float64 `json:"jitter"`
	LossPct *float64 `json:"loss_pct"`
	Bursts  int      `json:"bursts"`
	Rounds  int      `json:"rounds"`
	// Hours is the last 24 hours, oldest first, one entry per clock hour ending
	// with the current one: the worst single round's loss in percent, or null
	// for an hour with no measured round.
	Hours []*float64 `json:"hours"`
}

const (
	summaryDefault = 4 * time.Hour
	summaryMax     = 24 * time.Hour // what the in-memory ring holds
)

func (a *webApp) handleSummary(w http.ResponseWriter, r *http.Request) {
	win := summaryDefault
	if v := r.URL.Query().Get("window"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil || d < time.Minute || d > summaryMax {
			jsonErr(w, http.StatusBadRequest, "window must be a duration from 1m to 24h, such as 1h or 4h")
			return
		}
		win = d
	}
	if nodeID, _ := strconv.ParseInt(r.URL.Query().Get("node"), 10, 64); nodeID > 0 {
		sum, err := buildNodeSummary(a.store, nodeID, win, time.Now())
		if err != nil {
			internalErr(w, err)
			return
		}
		writeJSON(w, sum)
		return
	}
	writeJSON(w, buildSummary(a.store, a.run.Targets(), win, time.Now()))
}

func buildSummary(store *Store, ts []TargetCfg, win time.Duration, now time.Time) Summary {
	out := Summary{Window: int64(win / time.Second), Counts: map[string]int{}, Targets: []summaryItem{}}
	for _, t := range ts {
		day := store.Recent(t.Name, now.Add(-24*time.Hour).Unix())
		it := summaryItem{ID: t.ID, UID: t.UID, Name: t.Name, Group: t.Group, Type: t.Type, Addr: targetAddr(t)}
		it.Status = targetStatus(since(day, now.Add(-4*time.Hour).Unix()))
		_, it.ProbeError = latestState(day)
		for i := len(day) - 1; i >= 0; i-- {
			if day[i].C > 0 && it.CertExpires == 0 {
				it.CertExpires = day[i].C
			}
			if day[i].Ph != nil && it.HTTPPhases == nil {
				it.HTTPPhases = day[i].Ph
			}
			if it.CertExpires > 0 && it.HTTPPhases != nil {
				break
			}
		}
		fillWindow(&it, since(day, now.Add(-win).Unix()))
		it.Hours = lossHours(day, now)
		out.Counts[it.Status]++
		out.Targets = append(out.Targets, it)
	}
	sort.SliceStable(out.Targets, func(i, j int) bool {
		a, b := out.Targets[i], out.Targets[j]
		if statusRank[a.Status] != statusRank[b.Status] {
			return statusRank[a.Status] < statusRank[b.Status]
		}
		if la, lb := orNeg(a.LossPct), orNeg(b.LossPct); la != lb {
			return la > lb
		}
		if pa, pb := orNeg(a.P95), orNeg(b.P95); pa != pb {
			return pa > pb
		}
		return a.Name < b.Name
	})
	return out
}

// since returns the rounds at or after t; rec is oldest first.
func since(rec []Round, t int64) []Round {
	i := sort.Search(len(rec), func(i int) bool { return rec[i].T >= t })
	return rec[i:]
}

func fillWindow(it *summaryItem, rec []Round) {
	var sent, recv int
	var pool []float64
	jit, jn := 0.0, 0
	for _, r := range rec {
		if r.S == 0 {
			continue
		}
		it.Rounds++
		sent += r.S
		recv += r.R
		if r.B {
			it.Bursts++
		}
		pool = append(pool, r.MS...)
		if j, ok := roundJitter(r.MS); ok {
			jit += j
			jn++
		}
	}
	if it.Rounds == 0 {
		return
	}
	if sent > 0 {
		it.LossPct = ptr(round2(100 * float64(sent-recv) / float64(sent)))
	}
	if len(pool) > 0 {
		sort.Float64s(pool)
		it.P50, it.P95 = ptr(pct(pool, 50)), ptr(pct(pool, 95))
	}
	if jn > 0 {
		it.Jitter = ptr(round2(jit / float64(jn)))
	}
}

// lossHours buckets the last 24 clock hours (the current one last) by the worst
// round's loss.
func lossHours(rec []Round, now time.Time) []*float64 {
	out := make([]*float64, 24)
	first := now.Unix()/bucketSec*bucketSec - 23*bucketSec
	for _, r := range rec {
		if r.S == 0 || r.T < first {
			continue
		}
		i := int((r.T - first) / bucketSec)
		if i >= 24 {
			continue
		}
		l := round2(100 * float64(r.S-r.R) / float64(r.S))
		if out[i] == nil || l > *out[i] {
			out[i] = ptr(l)
		}
	}
	return out
}

func ptr(v float64) *float64 { return &v }

func orNeg(p *float64) float64 {
	if p == nil {
		return -1
	}
	return *p
}
