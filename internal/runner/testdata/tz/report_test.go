package tz

import (
	"testing"
	"time"
)

// TestReportName expects the UTC date, as on a CI machine set to UTC. On a
// machine whose zone has another date at the moment, it fails.
func TestReportName(t *testing.T) {
	want := "report-" + time.Now().UTC().Format("2006-01-02") + ".csv"
	if got := ReportName(); got != want {
		t.Fatalf("ReportName() = %q, want %q", got, want)
	}
}

// TestReportNameUTCAware compares like with like, so the zone does not matter.
func TestReportNameUTCAware(t *testing.T) {
	name := func(tm time.Time) string { return "report-" + tm.Format("2006-01-02") + ".csv" }
	before := name(time.Now())
	got := ReportName()
	if after := name(time.Now()); got != before && got != after { // the day may turn in between
		t.Fatalf("ReportName() = %q, want %q", got, after)
	}
}
