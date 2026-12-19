package main

// --- Usage: Claude pool quotas, burn rate, alerts, per-session tokens ---
//
// Pools come from `omp usage --json` (personal pool, default profile) and
// `omp --profile neu usage --json` (NEU pool). Both take a few seconds, so
// the server caches them, refreshes every 5 minutes in the background and
// at most once a minute on demand. Each fetch appends usedFraction to a
// small time series (usage-history.json in the state dir, two days) from
// which the burn rate (%/hour over the last hour) and the projection at
// reset are computed. When a limit crosses a threshold (config.json
// usageAlerts, default [40, 60]) one ntfy push goes out, once per
// threshold per window (usage-alerts.json remembers what fired).
//
// Per-session usage comes from Hermes's state.db (session_model_usage),
// opened read-only like history.

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// ------------------------------------------------------------- config

type usagePoolDef struct {
	ID       string   `json:"id"`
	Label    string   `json:"label"`
	Args     []string `json:"args"`               // omp arguments
	Provider string   `json:"provider,omitempty"` // omp usage report provider (default anthropic)
	Optional bool     `json:"optional,omitempty"` // hide the pool when omp has no report for it
	Agents   []string `json:"agents"`             // who draws from this pool (display only)
}

type usageConfig struct {
	UsageAlerts   []int          `json:"usageAlerts"`
	UsagePools    []usagePoolDef `json:"usagePools"`
	NtfyServer    string         `json:"ntfyServer"`
	NtfyTopicFile string         `json:"ntfyTopicFile"`
	NtfyClickURL  string         `json:"ntfyClickUrl"`
}

var defaultUsagePools = []usagePoolDef{
	{ID: "personal", Label: "Personal", Args: []string{"usage", "--json"},
		Agents: []string{"Hermes gateway (Discord)", "Hermes in Emacs (ACP)", "omp (default profile)"}},
	{ID: "neu", Label: "NEU", Args: []string{"--profile", "neu", "usage", "--json"},
		Agents: []string{"Hermes subagents (delegate_task)", "omp --profile neu"}},
	// omp reads the OpenCode Go plan's windows (rolling 5-hour, weekly,
	// monthly) from its own provider report; no separate opencode CLI call.
	{ID: "opencode-go", Label: "OpenCode Go", Args: []string{"usage", "--json"}, Provider: "opencode-go", Optional: true,
		Agents: []string{"opencode-go models (DeepSeek V4.1 Flash …)"}},
}

func loadUsageConfig() usageConfig {
	var c usageConfig
	if data, err := os.ReadFile(configPath()); err == nil {
		json.Unmarshal(data, &c)
	}
	if len(c.UsageAlerts) == 0 {
		c.UsageAlerts = []int{40, 60}
	}
	sort.Ints(c.UsageAlerts)
	if len(c.UsagePools) == 0 {
		c.UsagePools = defaultUsagePools
	}
	if c.NtfyServer == "" {
		c.NtfyServer = "https://ntfy.sh"
	}
	if c.NtfyTopicFile == "" {
		home, _ := os.UserHomeDir()
		c.NtfyTopicFile = filepath.Join(home, ".config", "agent-ntfy", "topic")
	}
	if c.NtfyClickURL == "" {
		c.NtfyClickURL = "https://vps.tail346cfb.ts.net:8443/"
	}
	return c
}

// ------------------------------------------------------- omp JSON

type ompUsageJSON struct {
	GeneratedAt int64 `json:"generatedAt"`
	Reports     []struct {
		Provider  string `json:"provider"`
		FetchedAt int64  `json:"fetchedAt"`
		Limits    []struct {
			ID     string `json:"id"`
			Label  string `json:"label"`
			Window struct {
				ID         string `json:"id"`
				Label      string `json:"label"`
				DurationMs int64  `json:"durationMs"`
				ResetsAt   int64  `json:"resetsAt"`
			} `json:"window"`
			Amount struct {
				Used         *float64 `json:"used"`
				Limit        *float64 `json:"limit"`
				UsedFraction *float64 `json:"usedFraction"`
				Unit         string   `json:"unit"`
			} `json:"amount"`
			Status string `json:"status"`
		} `json:"limits"`
	} `json:"reports"`
}

// usageLimit is one quota window of one pool, as served by /api/usage.
type usageLimit struct {
	ID         string  `json:"id"`     // anthropic:5h
	Window     string  `json:"window"` // 5h, 7d, ...
	Label      string  `json:"label"`  // 5-hour, 7-day
	Pct        float64 `json:"pct"`    // 0..100
	ResetsAt   int64   `json:"resetsAt,omitempty"`
	DurationMs int64   `json:"durationMs,omitempty"`
	Status     string  `json:"status,omitempty"`
	Level      int     `json:"level"` // 0 <40, 1 <60, 2 <80, 3 ≥80
	// Burn rate and projection (see project).
	RatePerHour      *float64 `json:"ratePerHour,omitempty"`
	RateSource       string   `json:"rateSource,omitempty"` // "1h" or "window"
	ProjectedAtReset *float64 `json:"projectedAtReset,omitempty"`
	HitsFullAt       int64    `json:"hitsFullAt,omitempty"` // ms; only if before reset
}

func windowLabel(id, fallback string) string {
	switch id {
	case "5h":
		return "5-hour"
	case "7d":
		return "7-day"
	case "monthly":
		return "monthly"
	}
	if fallback != "" {
		return fallback
	}
	return id
}

// parseOmpUsage keeps the Anthropic (Claude) limits of one omp report.
func parseOmpUsage(data []byte) (limits []usageLimit, fetchedAt int64, err error) {
	return parseOmpUsageFor(data, "anthropic")
}

// parseOmpUsageFor keeps the limits of the provider's report in omp's
// `usage --json` output ("anthropic" for the Claude pools, "opencode-go"
// for the OpenCode Go plan).
func parseOmpUsageFor(data []byte, provider string) (limits []usageLimit, fetchedAt int64, err error) {
	if provider == "" {
		provider = "anthropic"
	}
	var u ompUsageJSON
	if err := json.Unmarshal(data, &u); err != nil {
		return nil, 0, err
	}
	found := false
	for _, r := range u.Reports {
		if r.Provider != provider {
			continue
		}
		found = true
		fetchedAt = r.FetchedAt
		for _, l := range r.Limits {
			ul := usageLimit{ID: l.ID, Window: l.Window.ID, Label: windowLabel(l.Window.ID, l.Window.Label),
				ResetsAt: l.Window.ResetsAt, DurationMs: l.Window.DurationMs, Status: l.Status}
			switch {
			case l.Amount.UsedFraction != nil:
				ul.Pct = *l.Amount.UsedFraction * 100
			case l.Amount.Used != nil && l.Amount.Limit != nil && *l.Amount.Limit > 0:
				ul.Pct = *l.Amount.Used / *l.Amount.Limit * 100
			}
			ul.Pct = math.Round(ul.Pct*10) / 10
			ul.Level = usageLevel(ul.Pct)
			limits = append(limits, ul)
		}
	}
	if fetchedAt == 0 {
		fetchedAt = u.GeneratedAt
	}
	if !found {
		return nil, fetchedAt, fmt.Errorf("no %s report", provider)
	}
	return limits, fetchedAt, nil
}

func usageLevel(pct float64) int {
	switch {
	case pct >= 80:
		return 3
	case pct >= 60:
		return 2
	case pct >= 40:
		return 1
	}
	return 0
}

// ------------------------------------------------- burn rate math

type usageSample struct {
	T   int64   `json:"t"` // ms
	Pct float64 `json:"p"`
}

const (
	historyKeep  = 48 * time.Hour
	rateLookback = time.Hour
	rateMinSpan  = 10 * time.Minute
	// windowMinSpan: the whole-window average (used until an hour of
	// samples exists) needs this much of the window behind it.
	windowMinSpan = 30 * time.Minute
)

// burnRate is the %/hour over the last hour of samples inside the current
// window (samples before windowStart belong to the previous window).
func burnRate(samples []usageSample, now time.Time, windowStart int64) (float64, bool) {
	from := now.Add(-rateLookback).UnixMilli()
	if windowStart > from {
		from = windowStart
	}
	var first, last *usageSample
	for i := range samples {
		s := &samples[i]
		if s.T < from || s.T > now.UnixMilli() {
			continue
		}
		if first == nil || s.T < first.T {
			first = s
		}
		if last == nil || s.T > last.T {
			last = s
		}
	}
	if first == nil || last == nil {
		return 0, false
	}
	span := time.Duration(last.T-first.T) * time.Millisecond
	if span < rateMinSpan {
		return 0, false
	}
	r := (last.Pct - first.Pct) / span.Hours()
	if r < 0 {
		r = 0
	}
	return r, true
}

// project fills the rate and projection fields of l: the last-hour rate
// when the series is long enough, else the window's average so far.
func project(l *usageLimit, samples []usageSample, now time.Time) {
	if l.ResetsAt == 0 || l.DurationMs == 0 {
		return
	}
	start := l.ResetsAt - l.DurationMs
	rate, ok := burnRate(samples, now, start)
	src := "1h"
	if !ok {
		elapsed := time.Duration(now.UnixMilli()-start) * time.Millisecond
		if elapsed < windowMinSpan {
			return // too early in the window for an average to mean much
		}
		rate, src = l.Pct/elapsed.Hours(), "window"
	}
	rate = math.Round(rate*10) / 10
	l.RatePerHour, l.RateSource = &rate, src
	left := time.Duration(l.ResetsAt-now.UnixMilli()) * time.Millisecond
	if left < 0 {
		left = 0
	}
	p := math.Round((l.Pct+rate*left.Hours())*10) / 10
	l.ProjectedAtReset = &p
	if rate > 0 && l.Pct < 100 {
		toFull := time.Duration((100 - l.Pct) / rate * float64(time.Hour))
		if toFull < left {
			l.HitsFullAt = now.Add(toFull).UnixMilli()
		}
	}
}

// appendSample adds a sample and drops ones older than historyKeep.
func appendSample(s []usageSample, smp usageSample, now time.Time) []usageSample {
	cut := now.Add(-historyKeep).UnixMilli()
	out := s[:0]
	for _, x := range s {
		if x.T >= cut && x.T != smp.T {
			out = append(out, x)
		}
	}
	return append(out, smp)
}

// ------------------------------------------------- alert thresholds

type alertState struct {
	ResetsAt int64 `json:"resetsAt"`
	Fired    []int `json:"fired"`
}

// sameWindow treats reset times within 10 minutes as one window (omp
// reports some reset times with jitter).
func sameWindow(a, b int64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d < int64(10*time.Minute/time.Millisecond)
}

// checkThresholds returns the highest threshold newly crossed (0 if none)
// and updates st: thresholds fire once per window; a new window clears them.
func checkThresholds(st *alertState, pct float64, resetsAt int64, thresholds []int) int {
	if resetsAt != 0 && !sameWindow(st.ResetsAt, resetsAt) {
		st.ResetsAt, st.Fired = resetsAt, nil
	}
	fired := map[int]bool{}
	for _, f := range st.Fired {
		fired[f] = true
	}
	hit := 0
	for _, th := range thresholds {
		if pct >= float64(th) && !fired[th] {
			st.Fired = append(st.Fired, th)
			if th > hit {
				hit = th
			}
		}
	}
	sort.Ints(st.Fired)
	return hit
}

// ----------------------------------------------------- server state

type usagePool struct {
	ID        string       `json:"id"`
	Label     string       `json:"label"`
	Agents    []string     `json:"agents"`
	Limits    []usageLimit `json:"limits"`
	FetchedAt int64        `json:"fetchedAt,omitempty"` // ms, by omp
	Error     string       `json:"error,omitempty"`
}

type usageTracker struct {
	mu          sync.Mutex
	fetchMu     sync.Mutex // one fetch at a time
	pools       map[string]*usagePool
	lastFetched time.Time
	lastAttempt time.Time
	history     map[string][]usageSample
	alerts      map[string]*alertState
	loaded      bool
	// Hooks (tests replace them).
	run    func(ctx context.Context, args []string) ([]byte, error)
	notify func(title, body string, priority int) error
	now    func() time.Time
}

var usage = newUsageTracker()

func newUsageTracker() *usageTracker {
	return &usageTracker{
		pools:   map[string]*usagePool{},
		history: map[string][]usageSample{},
		alerts:  map[string]*alertState{},
		run: func(ctx context.Context, args []string) ([]byte, error) {
			cmd := command("omp", args...)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			out, err := runCtx(ctx, cmd)
			if err != nil {
				msg := strings.TrimSpace(stderr.String())
				if len(msg) > 200 {
					msg = msg[:200]
				}
				return nil, fmt.Errorf("omp %s: %v %s", strings.Join(args, " "), err, msg)
			}
			return out, nil
		},
		notify: ntfySend,
		now:    time.Now,
	}
}

// runCtx runs cmd and returns its stdout, killing it when ctx ends.
func runCtx(ctx context.Context, cmd *exec.Cmd) ([]byte, error) {
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		return out.Bytes(), err
	case <-ctx.Done():
		cmd.Process.Kill()
		<-done
		return nil, ctx.Err()
	}
}

func usageHistoryPath() string { return filepath.Join(stateDir(), "usage-history.json") }
func usageAlertsPath() string  { return filepath.Join(stateDir(), "usage-alerts.json") }

func (u *usageTracker) loadState() {
	if u.loaded {
		return
	}
	u.loaded = true
	if data, err := os.ReadFile(usageHistoryPath()); err == nil {
		json.Unmarshal(data, &u.history)
	}
	if data, err := os.ReadFile(usageAlertsPath()); err == nil {
		json.Unmarshal(data, &u.alerts)
	}
	if u.history == nil {
		u.history = map[string][]usageSample{}
	}
	if u.alerts == nil {
		u.alerts = map[string]*alertState{}
	}
}

func writeJSONAtomic(path string, v interface{}) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	os.MkdirAll(filepath.Dir(path), 0700)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

type pendingAlert struct {
	title, body string
	priority    int
}

// refresh fetches every pool, records samples, fires alerts. Concurrent
// calls wait for the running fetch instead of starting another.
func (u *usageTracker) refresh(ctx context.Context) {
	u.fetchMu.Lock()
	defer u.fetchMu.Unlock()
	cfg := loadUsageConfig()
	u.mu.Lock()
	u.loadState()
	u.lastAttempt = u.now()
	u.mu.Unlock()

	type res struct {
		def    usagePoolDef
		limits []usageLimit
		at     int64
		err    error
	}
	results := make([]res, len(cfg.UsagePools))
	var wg sync.WaitGroup
	for i, def := range cfg.UsagePools {
		wg.Add(1)
		go func(i int, def usagePoolDef) {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, 45*time.Second)
			defer cancel()
			out, err := u.run(cctx, def.Args)
			r := res{def: def, err: err}
			if err == nil {
				r.limits, r.at, r.err = parseOmpUsageFor(out, def.Provider)
			}
			results[i] = r
		}(i, def)
	}
	wg.Wait()

	now := u.now()
	var alerts []pendingAlert
	u.mu.Lock()
	anyOK := false
	for _, r := range results {
		p := u.pools[r.def.ID]
		if p == nil {
			p = &usagePool{}
			u.pools[r.def.ID] = p
		}
		p.ID, p.Label, p.Agents = r.def.ID, r.def.Label, r.def.Agents
		if r.err != nil {
			if r.def.Optional && strings.HasPrefix(r.err.Error(), "no ") {
				// An optional subscription the account does not have: no row.
				p.Error, p.Limits, p.FetchedAt = "", nil, 0
				continue
			}
			p.Error = r.err.Error()
			log.Printf("usage: %s: %v", r.def.ID, r.err)
			continue
		}
		anyOK = true
		p.Error, p.FetchedAt = "", r.at
		for i := range r.limits {
			l := &r.limits[i]
			key := r.def.ID + ":" + l.Window
			u.history[key] = appendSample(u.history[key], usageSample{T: now.UnixMilli(), Pct: l.Pct}, now)
			project(l, u.history[key], now)
			st := u.alerts[key]
			if st == nil {
				st = &alertState{}
				u.alerts[key] = st
			}
			if th := checkThresholds(st, l.Pct, l.ResetsAt, cfg.UsageAlerts); th > 0 {
				alerts = append(alerts, alertFor(p.Label, *l, now, th, cfg.UsageAlerts))
			}
		}
		p.Limits = r.limits
	}
	if anyOK {
		u.lastFetched = now
	}
	hist, al := u.history, u.alerts
	if err := writeJSONAtomic(usageHistoryPath(), hist); err != nil {
		log.Printf("usage: save history: %v", err)
	}
	if err := writeJSONAtomic(usageAlertsPath(), al); err != nil {
		log.Printf("usage: save alerts: %v", err)
	}
	u.mu.Unlock()

	for _, a := range alerts {
		if err := u.notify(a.title, a.body, a.priority); err != nil {
			log.Printf("usage: ntfy: %v", err)
		} else {
			log.Printf("usage: alert sent: %s", a.title)
		}
	}
}

func fmtDur(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	h := int(d.Hours())
	m := int(d.Minutes()) % 60
	switch {
	case h >= 48:
		return fmt.Sprintf("%dd %dh", h/24, h%24)
	case h > 0:
		return fmt.Sprintf("%dh %02dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}

func alertFor(pool string, l usageLimit, now time.Time, th int, all []int) pendingAlert {
	title := fmt.Sprintf("Claude %s %s at %.0f%%", pool, l.Label, l.Pct)
	var parts []string
	if l.ResetsAt > 0 {
		r := time.UnixMilli(l.ResetsAt)
		layout := "Mon 15:04"
		if r.Sub(now) < 20*time.Hour {
			layout = "15:04"
		}
		parts = append(parts, fmt.Sprintf("Resets %s (in %s)", r.Local().Format(layout), fmtDur(r.Sub(now))))
	}
	if l.RatePerHour != nil {
		s := fmt.Sprintf("burning %.1f%%/h", *l.RatePerHour)
		if l.HitsFullAt > 0 {
			s += fmt.Sprintf(", hits 100%% in %s", fmtDur(time.UnixMilli(l.HitsFullAt).Sub(now)))
		} else if l.ProjectedAtReset != nil {
			s += fmt.Sprintf(", ~%.0f%% at reset", math.Min(*l.ProjectedAtReset, 100))
		}
		parts = append(parts, s)
	}
	prio := 3
	if len(all) > 0 && th >= all[len(all)-1] {
		prio = 4
	}
	return pendingAlert{title: title, body: strings.Join(parts, " · "), priority: prio}
}

// ntfySend posts one push through the JSON publish API; no topic file, no push.
func ntfySend(title, body string, priority int) error {
	cfg := loadUsageConfig()
	data, err := os.ReadFile(cfg.NtfyTopicFile)
	if err != nil {
		return fmt.Errorf("no ntfy topic (%s)", cfg.NtfyTopicFile)
	}
	topic := strings.TrimSpace(string(data))
	if topic == "" {
		return fmt.Errorf("empty ntfy topic")
	}
	payload, _ := json.Marshal(map[string]interface{}{
		"topic": topic, "title": title, "message": body, "priority": priority,
		"tags": []string{"bar_chart"}, "click": cfg.NtfyClickURL,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimSuffix(cfg.NtfyServer, "/")+"/", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("ntfy: %s", resp.Status)
	}
	return nil
}

const (
	usageEvery      = 5 * time.Minute
	usageMinRefresh = 60 * time.Second
	usageStaleAfter = 12 * time.Minute
)

func (u *usageTracker) loop() {
	for {
		u.refresh(context.Background())
		time.Sleep(usageEvery)
	}
}

type usageResponse struct {
	Pools       []usagePool `json:"pools"`
	LastFetched int64       `json:"lastFetched,omitempty"`
	Stale       bool        `json:"stale"`
	Fetching    bool        `json:"fetching,omitempty"`
	Alerts      []int       `json:"alerts"`
	Now         int64       `json:"now"`
	Spend       []poolSpend `json:"spend,omitempty"`
}

func (u *usageTracker) snapshot() usageResponse {
	cfg := loadUsageConfig()
	u.mu.Lock()
	defer u.mu.Unlock()
	now := u.now()
	r := usageResponse{Alerts: cfg.UsageAlerts, Now: now.UnixMilli()}
	for _, def := range cfg.UsagePools {
		if p := u.pools[def.ID]; p != nil {
			if def.Optional && len(p.Limits) == 0 && p.Error == "" {
				continue
			}
			cp := *p
			cp.Limits = append([]usageLimit(nil), p.Limits...)
			r.Pools = append(r.Pools, cp)
		} else {
			r.Pools = append(r.Pools, usagePool{ID: def.ID, Label: def.Label, Agents: def.Agents})
		}
	}
	if !u.lastFetched.IsZero() {
		r.LastFetched = u.lastFetched.UnixMilli()
	}
	r.Stale = u.lastFetched.IsZero() || now.Sub(u.lastFetched) > usageStaleAfter
	for _, p := range r.Pools {
		if p.Error != "" {
			r.Stale = true
		}
	}
	return r
}

// handleUsage: GET /api/usage[?refresh=1]. refresh fetches now unless the
// last attempt was under a minute ago; the first call waits for data.
func handleUsage(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	usage.mu.Lock()
	need := usage.lastFetched.IsZero() ||
		(r.URL.Query().Get("refresh") == "1" && usage.now().Sub(usage.lastAttempt) >= usageMinRefresh)
	usage.mu.Unlock()
	if need {
		ctx, cancel := context.WithTimeout(r.Context(), 50*time.Second)
		usage.refresh(ctx)
		cancel()
	}
	resp := usage.snapshot()
	if db, err := getHistoryDB(); err == nil {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		resp.Spend, _ = querySpendToday(ctx, db, usage.now())
		cancel()
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	json.NewEncoder(w).Encode(resp)
}

// ------------------------------------------------ per-session usage

type tokenTotals struct {
	Calls      int64   `json:"calls"`
	Input      int64   `json:"input"`
	Output     int64   `json:"output"`
	CacheRead  int64   `json:"cacheRead"`
	CacheWrite int64   `json:"cacheWrite"`
	Reasoning  int64   `json:"reasoning"`
	CostUSD    float64 `json:"costUsd"`
}

func (t *tokenTotals) add(o tokenTotals) {
	t.Calls += o.Calls
	t.Input += o.Input
	t.Output += o.Output
	t.CacheRead += o.CacheRead
	t.CacheWrite += o.CacheWrite
	t.Reasoning += o.Reasoning
	t.CostUSD += o.CostUSD
}

type usageRow struct {
	Model    string `json:"model"`
	Provider string `json:"provider"`
	Task     string `json:"task"`
	tokenTotals
}

type sessionUsage struct {
	ID         string      `json:"id"`
	Title      string      `json:"title,omitempty"`
	Source     string      `json:"source,omitempty"`
	Pool       string      `json:"pool"` // personal, neu, other
	Model      string      `json:"model,omitempty"`
	CostStatus string      `json:"costStatus,omitempty"`
	FirstSeen  float64     `json:"firstSeen,omitempty"`
	LastSeen   float64     `json:"lastSeen,omitempty"`
	Total      tokenTotals `json:"total"`
	Rows       []usageRow  `json:"rows"`
	Subagents  struct {
		Count int `json:"count"`
		tokenTotals
	} `json:"subagents"`
	// Rough context estimate (chars/4 of active messages + system prompt),
	// for when no live usage_update has been seen.
	ContextEstimate int64 `json:"contextEstimate,omitempty"`
}

// poolFor attributes a Hermes session to a Claude pool: subagents run on
// the NEU login (delegate_claude_config_dir), everything else on personal.
func poolFor(source, provider string) string {
	if provider != "" && !strings.HasPrefix(provider, "claude") && provider != "anthropic" {
		return "other"
	}
	if source == "subagent" {
		return "neu"
	}
	return "personal"
}

const usageCostExpr = `CASE WHEN actual_cost_usd > 0 THEN actual_cost_usd ELSE estimated_cost_usd END`

func querySessionUsage(ctx context.Context, db *sql.DB, id string) (sessionUsage, error) {
	su := sessionUsage{ID: id}
	var title, source, model sql.NullString
	err := db.QueryRowContext(ctx, `SELECT title, source, model FROM sessions WHERE id = ?`, id).Scan(&title, &source, &model)
	if err != nil && err != sql.ErrNoRows {
		return su, err
	}
	su.Title, su.Source, su.Model = title.String, source.String, model.String
	rows, err := db.QueryContext(ctx, `SELECT model, billing_provider, task, api_call_count, input_tokens, output_tokens,
       cache_read_tokens, cache_write_tokens, reasoning_tokens, `+usageCostExpr+`, COALESCE(cost_status, ''),
       COALESCE(first_seen, 0), COALESCE(last_seen, 0)
FROM session_model_usage WHERE session_id = ? ORDER BY last_seen DESC`, id)
	if err != nil {
		return su, err
	}
	defer rows.Close()
	provider := ""
	for rows.Next() {
		var r usageRow
		var status string
		var first, last float64
		if err := rows.Scan(&r.Model, &r.Provider, &r.Task, &r.Calls, &r.Input, &r.Output, &r.CacheRead, &r.CacheWrite,
			&r.Reasoning, &r.CostUSD, &status, &first, &last); err != nil {
			return su, err
		}
		su.Total.add(r.tokenTotals)
		su.Rows = append(su.Rows, r)
		if status != "" && su.CostStatus == "" {
			su.CostStatus = status
		}
		if su.FirstSeen == 0 || (first > 0 && first < su.FirstSeen) {
			su.FirstSeen = first
		}
		if last > su.LastSeen {
			su.LastSeen = last
		}
		if r.Task == "" && provider == "" {
			provider = r.Provider
			if su.Model == "" {
				su.Model = r.Model
			}
		}
	}
	if err := rows.Err(); err != nil {
		return su, err
	}
	if len(su.Rows) == 0 && !source.Valid {
		return su, sql.ErrNoRows
	}
	su.Pool = poolFor(su.Source, provider)
	// Subagents spawned by this session (they bill the NEU pool).
	var n sql.NullInt64
	var s tokenTotals
	err = db.QueryRowContext(ctx, `SELECT COUNT(DISTINCT s.id), COALESCE(SUM(u.api_call_count),0), COALESCE(SUM(u.input_tokens),0),
       COALESCE(SUM(u.output_tokens),0), COALESCE(SUM(u.cache_read_tokens),0), COALESCE(SUM(u.cache_write_tokens),0),
       COALESCE(SUM(u.reasoning_tokens),0), COALESCE(SUM(CASE WHEN u.actual_cost_usd > 0 THEN u.actual_cost_usd ELSE u.estimated_cost_usd END),0)
FROM sessions s JOIN session_model_usage u ON u.session_id = s.id WHERE s.parent_session_id = ?`, id).Scan(
		&n, &s.Calls, &s.Input, &s.Output, &s.CacheRead, &s.CacheWrite, &s.Reasoning, &s.CostUSD)
	if err == nil {
		su.Subagents.Count = int(n.Int64)
		su.Subagents.tokenTotals = s
	}
	// Context estimate; columns differ across Hermes versions, so failures are ignored.
	var chars sql.NullInt64
	if db.QueryRowContext(ctx, `SELECT COALESCE(SUM(LENGTH(COALESCE(content,'')) + LENGTH(COALESCE(tool_calls,''))), 0)
  + COALESCE((SELECT LENGTH(COALESCE(system_prompt,'')) FROM sessions WHERE id = ?), 0)
FROM messages WHERE session_id = ? AND active = 1`, id, id).Scan(&chars) == nil && chars.Int64 > 0 {
		su.ContextEstimate = chars.Int64 / 4
	}
	return su, nil
}

// querySessionCosts sums cost per session for history rows (one query).
func querySessionCosts(ctx context.Context, db *sql.DB, ids []string) (map[string]float64, error) {
	out := map[string]float64{}
	if len(ids) == 0 {
		return out, nil
	}
	ph := make([]string, len(ids))
	args := make([]interface{}, len(ids))
	for i, id := range ids {
		ph[i], args[i] = "?", id
	}
	rows, err := db.QueryContext(ctx, `SELECT session_id, SUM(`+usageCostExpr+`) FROM session_model_usage
WHERE session_id IN (`+strings.Join(ph, ",")+`) GROUP BY session_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var c float64
		if err := rows.Scan(&id, &c); err != nil {
			return nil, err
		}
		out[id] = math.Round(c*100) / 100
	}
	return out, rows.Err()
}

type poolSpend struct {
	Pool    string  `json:"pool"`
	CostUSD float64 `json:"costUsd"`
	Calls   int64   `json:"calls"`
}

// querySpendToday: API-equivalent cost since local midnight, per pool.
func querySpendToday(ctx context.Context, db *sql.DB, now time.Time) ([]poolSpend, error) {
	y, m, d := now.Date()
	midnight := time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	rows, err := db.QueryContext(ctx, `SELECT COALESCE(s.source, ''), u.billing_provider, SUM(u.api_call_count),
       SUM(CASE WHEN u.actual_cost_usd > 0 THEN u.actual_cost_usd ELSE u.estimated_cost_usd END)
FROM session_model_usage u LEFT JOIN sessions s ON s.id = u.session_id
WHERE u.last_seen >= ? GROUP BY 1, 2`, float64(midnight.Unix()))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	acc := map[string]*poolSpend{}
	for rows.Next() {
		var src, prov string
		var calls int64
		var cost float64
		if err := rows.Scan(&src, &prov, &calls, &cost); err != nil {
			return nil, err
		}
		p := poolFor(src, prov)
		if acc[p] == nil {
			acc[p] = &poolSpend{Pool: p}
		}
		acc[p].Calls += calls
		acc[p].CostUSD += cost
	}
	var out []poolSpend
	for _, k := range []string{"personal", "neu", "other"} {
		if a := acc[k]; a != nil {
			a.CostUSD = math.Round(a.CostUSD*100) / 100
			out = append(out, *a)
		}
	}
	return out, rows.Err()
}

// handleUsageSession: GET /api/usage/session?id=<hermes id>, or ?ids=a,b,c
// for a cost-only map (history rows).
func handleUsageSession(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	db, err := getHistoryDB()
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, "state.db: "+err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	w.Header().Set("Content-Type", "application/json")
	if ids := r.URL.Query().Get("ids"); ids != "" {
		var ok []string
		for _, id := range strings.Split(ids, ",") {
			if validHermesID.MatchString(id) && len(ok) < 200 {
				ok = append(ok, id)
			}
		}
		costs, err := querySessionCosts(ctx, db, ok)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, err.Error())
			return
		}
		json.NewEncoder(w).Encode(map[string]interface{}{"costs": costs})
		return
	}
	id := r.URL.Query().Get("id")
	if !validHermesID.MatchString(id) {
		writeJSONError(w, http.StatusBadRequest, "invalid session id")
		return
	}
	su, err := querySessionUsage(ctx, db, id)
	if err == sql.ErrNoRows {
		writeJSONError(w, http.StatusNotFound, "no usage recorded for this session")
		return
	}
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, err.Error())
		return
	}
	json.NewEncoder(w).Encode(su)
}

func registerUsageRoutes(mux *http.ServeMux) {
	mux.HandleFunc("/api/usage", handleUsage)
	mux.HandleFunc("/api/usage/session", handleUsageSession)
}

// startUsage begins the background refresh (5 min) unless disabled with
// ACP_MOBILE_USAGE=0.
func startUsage() {
	if os.Getenv("ACP_MOBILE_USAGE") == "0" {
		return
	}
	go usage.loop()
}
