package main

import "testing"

func TestSanitizeRecordingFileID(t *testing.T) {
	cases := map[string]string{
		"3EB0ABC123":       "3EB0ABC123",
		"../../etc/passwd": "______etc_passwd",
		"a/b\\c":           "a_b_c",
		"":                 "call",
	}
	for in, want := range cases {
		if got := sanitizeRecordingFileID(in); got != want {
			t.Errorf("%q: got %q want %q", in, got, want)
		}
	}
}
