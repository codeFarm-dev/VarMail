package version

import "testing"

func TestNext(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"1.0.0.0", "1.0.0.1"},
		{"1.0.0.8", "1.0.0.9"},
		{"1.0.0.9", "1.0.0.10"},
		{"1.0.0.99", "1.0.0.100"},
		{"1.0.9.9", "1.0.9.10"},
		{"2.3.15.4", "2.3.15.5"},
	}
	for _, tc := range cases {
		got, err := Next(tc.in)
		if err != nil {
			t.Fatalf("Next(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("Next(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestNextInvalid(t *testing.T) {
	for _, in := range []string{"", "1.0.0", "1.0.0.0.0", "1.0.-1.0", "1.0.a.0"} {
		if _, err := Next(in); err == nil {
			t.Fatalf("Next(%q) expected error, got nil", in)
		}
	}
}
