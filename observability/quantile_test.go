package observability

import (
	"context"
	"github.com/weiloon1234/Foundry-Go/attribution"
	"github.com/weiloon1234/Foundry-Go/fault"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestQuantilesCombineHistogramsAndExposeOverflow(t *testing.T) {
	buckets := make([]uint64, len(DurationBuckets()))
	for i := 2; i < len(buckets); i++ {
		buckets[i] = 100
	}
	p, err := EstimateQuantile(buckets, 100, .95)
	if err != nil || !p.Available || p.Overflow || p.Seconds < .010 || p.Seconds > .025 {
		t.Fatal(p, err)
	}
	overflow, _ := EstimateQuantile(make([]uint64, len(buckets)), 5, .95)
	if !overflow.Overflow || !overflow.Available {
		t.Fatal(overflow)
	}
	empty, _ := EstimateQuantile(make([]uint64, len(buckets)), 0, .95)
	if empty.Available {
		t.Fatal(empty)
	}
	buckets[0] = 101
	if _, err := EstimateQuantile(buckets, 100, .95); err == nil {
		t.Fatal("invalid histogram accepted")
	}
}
func TestCompletedSpanRetainsDeclaredRouteWithoutChangingOperation(t *testing.T) {
	reports := make(chan ErrorReport, 1)
	recorder, err := New(DefaultConfig(), func(_ context.Context, r ErrorReport) error { reports <- r; return nil })
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = recorder.Run(t.Context()) }()
	_, span, err := recorder.Start(context.Background(), Operation{Kind: HTTP, Name: "request"})
	if err != nil {
		t.Fatal(err)
	}
	span.EndWithRoute(Result{Status: 500}, fault.Diagnostic{}, attribution.Route{Method: "GET", Name: "accounts.show"})
	select {
	case report := <-reports:
		if report.Entry.Route.Name != "accounts.show" || report.Entry.Operation.Name != "request" {
			t.Fatal(report.Entry)
		}
	case <-time.After(time.Second):
		t.Fatal("missing report")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := recorder.Close(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestStructuredSamplesReuseValidatedCollectors(t *testing.T) {
	r, err := New(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.RegisterCollector("sample.test", func(w *MetricWriter) {
		w.Gauge("sample_test_value", "test", 7, Label{Name: "connection", Value: "primary"})
	}); err != nil {
		t.Fatal(err)
	}
	samples := r.CollectSamples()
	found := false
	for _, sample := range samples {
		if sample.Name == "sample_test_value" {
			found = sample.Value == 7 && sample.Labels == `{connection="primary"}`
		}
	}
	if !found {
		t.Fatal("structured collector sample missing")
	}
	samples[0].Name = "changed"
	if r.CollectSamples()[0].Name == "changed" {
		t.Fatal("sample aliases owner")
	}
}

func TestStructuredSamplesRefuseCollectorsClaimingBuiltInFamilies(t *testing.T) {
	r, err := New(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.RegisterCollector("builtin.claim", func(w *MetricWriter) {
		w.Counter("foundry_operations_total", "claimed by a collector", 5)
	}); err != nil {
		t.Fatal(err)
	}
	for _, sample := range r.CollectSamples() {
		if sample.Name == "foundry_operations_total" {
			t.Fatalf("a collector claimed a built-in family in the structured samples: %+v", sample)
		}
	}
	if failures := r.Snapshot().CollectorFailures; failures != 1 {
		t.Fatalf("collector failures = %d, want 1 for the refused claim", failures)
	}
}

func TestScrapeAndStructuredSamplesRefuseTheSameBuiltInFamilies(t *testing.T) {
	for _, name := range builtinFamilyNames {
		r, err := New(DefaultConfig())
		if err != nil {
			t.Fatal(err)
		}
		if err := r.RegisterCollector("claim", func(w *MetricWriter) {
			if strings.HasSuffix(name, "_total") {
				w.Counter(name, "claimed", 1)
			} else {
				w.Gauge(name, "claimed", 1)
			}
		}); err != nil {
			t.Fatal(err)
		}
		for _, sample := range r.CollectSamples() {
			if sample.Name == name && sample.Help == "claimed" {
				t.Errorf("%s: structured samples accepted a claimed built-in family", name)
			}
		}
		var text strings.Builder
		if err := r.WritePrometheus(&text); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(text.String(), "claimed") {
			t.Errorf("%s: scrape accepted a claimed built-in family", name)
		}
		if r.collectorFailures.Load() < 1 {
			t.Errorf("%s: claim not counted as a collector failure", name)
		}
	}
}

func TestOrdinaryCollectorNameAppearsInScrapeAndStructuredSamples(t *testing.T) {
	r, err := New(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.RegisterCollector("ordinary", func(w *MetricWriter) { w.Gauge("ordinary_value", "ordinary", 3) }); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, sample := range r.CollectSamples() {
		found = found || sample.Name == "ordinary_value" && sample.Value == 3
	}
	var text strings.Builder
	if err := r.WritePrometheus(&text); err != nil {
		t.Fatal(err)
	}
	if !found || !strings.Contains(text.String(), "ordinary_value 3") {
		t.Fatalf("ordinary collector missing: structured %v, scrape %v", found, strings.Contains(text.String(), "ordinary_value 3"))
	}
}

func TestBuiltInFamilyNamesEqualTheFoundryFamiliesOfAScrape(t *testing.T) {
	r, err := New(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	_, span, err := r.Start(context.Background(), Operation{Kind: HTTP, Name: "users.list"})
	if err != nil {
		t.Fatal(err)
	}
	span.End(Result{Status: 200})
	var text strings.Builder
	if err := r.WritePrometheus(&text); err != nil {
		t.Fatal(err)
	}
	foreign := &exposition{families: make(map[string]*metricFamily)}
	writeRuntimeMetrics(foreign)
	writeProcessMetrics(foreign)
	scraped := map[string]bool{}
	for _, line := range strings.Split(text.String(), "\n") {
		if fields := strings.Fields(line); len(fields) == 4 && fields[0] == "#" && fields[1] == "TYPE" && foreign.families[fields[2]] == nil {
			scraped[fields[2]] = true
		}
	}
	table := builtinFamilySet
	for name := range scraped {
		if !table[name] {
			t.Errorf("scrape writes %s, which builtinFamilyNames does not list", name)
		}
	}
	for name := range table {
		if !scraped[name] {
			t.Errorf("builtinFamilyNames lists %s, which the scrape does not write", name)
		}
	}
}

func TestStructuredSamplesKeepEveryCollectorGaugeThatFitsTheFamilyCap(t *testing.T) {
	r, err := New(DefaultConfig())
	if err != nil {
		t.Fatal(err)
	}
	present := &exposition{families: make(map[string]*metricFamily)}
	writeRuntimeMetrics(present)
	writeProcessMetrics(present)
	fit := maxExpositionFamilies - len(present.families)
	if err := r.RegisterCollector("many", func(w *MetricWriter) {
		for i := range fit {
			w.Gauge("capacity_value_"+strconv.Itoa(i), "capacity", 1)
		}
	}); err != nil {
		t.Fatal(err)
	}
	count := 0
	for _, sample := range r.CollectSamples() {
		if strings.HasPrefix(sample.Name, "capacity_value_") {
			count++
		}
	}
	if count != fit || r.Snapshot().CollectorFailures != 0 {
		t.Fatalf("kept %d of %d gauges, collector failures %d", count, fit, r.Snapshot().CollectorFailures)
	}
}
