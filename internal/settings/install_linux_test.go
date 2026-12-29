package settings

import (
	"strings"
	"testing"
)

func TestUnitEscapes(t *testing.T) {
	got := unit([]string{"/opt/my $apps/urdp", "-password", `a"b\c%d$e`}, "p%$", false)
	for _, want := range []string{
		`ExecStart="/opt/my $apps/urdp" "-password" "a\"b\\c%%d$$e"` + "\n",
		`Environment="URDP_PASSWORD=p%%$"` + "\n",
		"ExecStartPre=",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	if strings.Contains(unit([]string{"urdp"}, "", true), "DISPLAY") {
		t.Error("-screen brings its own display")
	}
}
