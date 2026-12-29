package settings

import (
	"flag"
	"os"
	"reflect"
	"testing"

	"golang.org/x/sys/windows"
)

func TestStartupCommand(t *testing.T) {
	exe := `C:\Program Files\urdp\urdp.exe`
	config := `C:\Users\Kevin\AppData\Roaming\urdp\settings.json`
	for _, args := range [][]string{
		{"-addr", ":8000", "-password", `has spaces and "quotes"`},
		{"-addr", ":8000", "-config", "relative.json", "-password", `has spaces and "quotes"`},
		{"--config=relative.json", "-addr", ":8000", "-password", `has spaces and "quotes"`},
	} {
		command := startupCommand(exe, args, config)
		decoded, err := windows.DecomposeCommandLine(command)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{exe, "-addr", ":8000", "-password", `has spaces and "quotes"`, "-config", config}
		if !reflect.DeepEqual(decoded, want) {
			t.Fatalf("decoded %q, want %q", decoded, want)
		}
		if got := startupCommand(exe, decoded[1:], config); got != command {
			t.Fatalf("command grew on relaunch: %q", got)
		}
	}
}

func TestStartupStripsInternalFlags(t *testing.T) {
	exe := `C:\urdp\urdp.exe`
	config := `C:\urdp\settings.json`
	for _, args := range [][]string{
		{"-boot-service", "-addr", ":8000", "-config", "old.json"},
		{"--boot-service=true", "-addr", ":8000", "-boot-worker"},
		{"-startup-action", "enable", "-addr", ":8000"},
		InstallArgs([]string{exe, "install", "-addr", ":8000"})[1:],
		{"--startup-action=disable", "--boot-worker=true", "-addr", ":8000"},
	} {
		got, err := windows.DecomposeCommandLine(startupCommand(exe, args, config))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{exe, "-addr", ":8000", "-config", config}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("decoded %q, want %q", got, want)
		}
	}
}

func TestStartupPreservesFlagLikePassword(t *testing.T) {
	for _, password := range []string{"-boot-service", "-boot-worker", "-config", "--startup-action=enable"} {
		got, err := windows.DecomposeCommandLine(startupCommand("urdp.exe", []string{"-password", password}, "settings.json"))
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"urdp.exe", "-password", password, "-config", "settings.json"}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("decoded %q, want %q", got, want)
		}
	}
}

func TestPlatformStartupPreservesPassword(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		t.Run(map[bool]string{false: "environment", true: "explicit"}[explicit], func(t *testing.T) {
			previousFlags, previousArgs := flag.CommandLine, os.Args
			defer func() { flag.CommandLine, os.Args = previousFlags, previousArgs }()
			flags := flag.NewFlagSet("urdp", flag.ContinueOnError)
			flags.String("password", "environment secret", "")
			flags.String("config", "", "")
			flag.CommandLine = flags
			args := []string{"-config", "settings.json"}
			want := "environment secret"
			if explicit {
				args = append(args, "-password", "explicit secret")
				want = "explicit secret"
			}
			if err := flags.Parse(args); err != nil {
				t.Fatal(err)
			}
			os.Args = append([]string{"urdp.exe"}, args...)
			startup, err := PlatformStartup(`C:\urdp\settings.json`)
			if err != nil {
				t.Fatal(err)
			}
			command := startup.(*windowsStartup).command
			decoded, err := windows.DecomposeCommandLine(command)
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			for i, arg := range decoded {
				if arg == "-password" {
					count++
					if i+1 >= len(decoded) || decoded[i+1] != want {
						t.Fatalf("wrong password in command")
					}
				}
			}
			if count != 1 {
				t.Fatalf("got %d password arguments, want 1", count)
			}
		})
	}
}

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
