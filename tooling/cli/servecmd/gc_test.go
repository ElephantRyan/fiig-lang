package servecmd

import "testing"

// fiig-bench G6: fiig serve sets its own GC target only when the operator
// set neither GOGC nor GOMEMLIMIT.
func TestServeSetsAGCTargetUnlessTheOperatorDid(t *testing.T) {
	cases := []struct {
		env  map[string]string
		want bool
	}{
		{map[string]string{}, true},
		{map[string]string{"GOGC": "100"}, false},
		{map[string]string{"GOGC": "off"}, false},
		{map[string]string{"GOMEMLIMIT": "512MiB"}, false},
		{map[string]string{"PATH": "/bin"}, true},
	}
	for _, c := range cases {
		lookup := func(k string) (string, bool) { v, ok := c.env[k]; return v, ok }
		if got := gcTarget(lookup); got != c.want {
			t.Errorf("%v: gcTarget = %v, want %v", c.env, got, c.want)
		}
	}
}
