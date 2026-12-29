package settings

import (
	"reflect"
	"testing"
)

func TestInstallArgs(t *testing.T) {
	for _, tc := range []struct{ args, want []string }{
		{[]string{"urdp"}, []string{"urdp"}},
		{[]string{"urdp", "-password", "install"}, []string{"urdp", "-password", "install"}},
		{[]string{"urdp", "install", "-addr", ":1"}, []string{"urdp", "-startup-action", "install", "-addr", ":1"}},
		{[]string{"urdp", "uninstall"}, []string{"urdp", "-startup-action", "uninstall"}},
	} {
		if got := InstallArgs(tc.args); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("InstallArgs(%q) = %q, want %q", tc.args, got, tc.want)
		}
	}
}
