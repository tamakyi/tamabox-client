package main

import "testing"

func TestCurrentClientVersionStripsBuildPrefix(t *testing.T) {
	old := clientVersion
	t.Cleanup(func() { clientVersion = old })

	for _, tc := range []struct {
		in   string
		want string
	}{
		{"v1.0.5", "1.0.5"},
		{"V1.0.5", "1.0.5"},
		{"1.0.5", "1.0.5"},
		{"  v1.0.5  ", "1.0.5"},
		{"", "dev"},
	} {
		clientVersion = tc.in
		if got := currentClientVersion(); got != tc.want {
			t.Fatalf("currentClientVersion with %q = %q, want %q", tc.in, got, tc.want)
		}
	}

	clientVersion = "v1.0.5"
	st := buildVersionStatus(&serverVersionInfo{LatestVersion: "1.0.5"})
	if st.Current != "1.0.5" || st.UpdateAvailable {
		t.Fatalf("status with v-prefixed version = %+v", st)
	}
}
