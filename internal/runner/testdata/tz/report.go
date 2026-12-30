// Package tz holds test fixtures for running tests in another time zone. It
// lives under testdata, so `go test ./...` skips it.
package tz

import "time"

// ReportName names today's report by the local date.
func ReportName() string { return "report-" + time.Now().Format("2006-01-02") + ".csv" }
