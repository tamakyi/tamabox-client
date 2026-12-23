//go:build windows

package main

import "testing"

func TestFeatureScheduleHelpers(t *testing.T) {
	if !featureScheduleDaysContains("0,4,6", 4) || featureScheduleDaysContains("0,4,6", 1) || featureScheduleDaysContains("", 0) {
		t.Fatal("weekday parsing is wrong")
	}
	if got := featureTimeOnBaseDate("21:30", 20, 0).Format("15:04"); got != "21:30" {
		t.Fatalf("parsed time=%q", got)
	}
	if got := featureTimeOnBaseDate("", 20, 15).Format("15:04"); got != "20:15" {
		t.Fatalf("fallback time=%q", got)
	}
	if got := featureScheduleDaysLabelForTest(""); got != "每天" {
		t.Fatalf("empty days label=%q", got)
	}
}

func featureScheduleDaysLabelForTest(days string) string {
	s := &settingsPage{}
	return s.featureScheduleDaysLabel(days)
}
