package main

import "testing"

func TestResolveBuildVersion(t *testing.T) {
	const sha = "0123456789abcdef0123456789abcdef01234567"
	const stamped = "0.2.32-nbb.0123456789ab"
	for _, tc := range []struct{ name, version, embedded, commit, buildType, want string }{
		{"manual", "0.2.32", "0.2.32\n", sha, "release", stamped},
		{"embedded", "", "0.2.32\n", sha, "release", stamped},
		{"ci", stamped, "0.2.32", sha, "release", stamped},
		{"unrelated version", "0.2.32-rc1", "0.2.32", sha, "release", "0.2.32-rc1"},
		{"source", "", "0.2.32\n", sha, "source", "0.2.32"},
		{"unknown revision", "", "0.2.32", "unknown", "release", "0.2.32"},
		{"invalid revision", "", "0.2.32", "0123456789abzz", "release", "0.2.32"},
		{"dev", "", "", sha, "source", "0.0.0-dev"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveBuildVersion(tc.version, tc.embedded, tc.commit, tc.buildType); got != tc.want {
				t.Fatalf("version = %q, want %q", got, tc.want)
			}
		})
	}
}
