package runner

import (
	"context"
	"strings"
	"testing"
	"time"
)

// At every hour, the zone chosen has a different date from UTC's.
func TestZoneAwayFromUTC(t *testing.T) {
	day := time.Date(2026, 12, 30, 0, 30, 0, 0, time.UTC)
	for h := range 24 {
		now := day.Add(time.Duration(h) * time.Hour)
		name := ZoneAwayFromUTC(now)
		loc, err := time.LoadLocation(name)
		if err != nil {
			t.Skipf("no time zone database: %v", err)
		}
		if now.In(loc).Day() == now.Day() {
			t.Errorf("at %s UTC, %s has the same date (%s)", now.Format("15:04"), name, now.In(loc))
		}
	}
}

// A test that takes the local date for the UTC date passes in UTC and fails in
// a zone whose date is not UTC's; one that compares like with like does not.
// The reproduce command sets TZ.
func TestRunTimeZone(t *testing.T) {
	t.Setenv("TZ", "UTC")
	zone := ZoneAwayFromUTC(time.Now())
	tests := []string{"TestReportName", "TestReportNameUTCAware"}
	for _, bins := range []*Binaries{newBinaries(t), nil} {
		opts := Options{Pkg: "./testdata/tz", Tests: tests, Count: 3, Binaries: bins}
		rs, err := Run(context.Background(), opts)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rs {
			if r.Status() != "stable" {
				t.Errorf("binaries %v: %s in UTC: %s, want stable", bins != nil, r.Name, r.Status())
			}
		}
		opts.Condition = Condition{TZ: zone}
		if rs, err = Run(context.Background(), opts); err != nil {
			t.Fatal(err)
		}
		if r := rs[0]; r.Status() != "failing" || !strings.HasPrefix(r.Repro, "TZ="+zone+" go test -run '^(TestReportName)$'") {
			t.Errorf("binaries %v: TestReportName in %s: %s, repro %q; want failing, with a repro that sets TZ", bins != nil, zone, r.Status(), r.Repro)
		}
		if r := rs[1]; r.Status() != "stable" {
			t.Errorf("binaries %v: TestReportNameUTCAware in %s: %s, want stable", bins != nil, zone, r.Status())
		}
	}
}
