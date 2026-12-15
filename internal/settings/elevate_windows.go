package settings

import (
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

// SHELLEXECUTEINFOW uses native alignment on both 32- and 64-bit Windows.
type shellExecuteInfo struct {
	Size       uint32
	Mask       uint32
	Window     windows.Handle
	Verb       *uint16
	File       *uint16
	Parameters *uint16
	Directory  *uint16
	Show       int32
	Instance   windows.Handle
	IDList     uintptr
	Class      *uint16
	ClassKey   windows.Handle
	HotKey     uint32
	Icon       windows.Handle
	Process    windows.Handle
}

func (s *windowsStartup) elevate(enabled bool) error {
	args, err := windows.DecomposeCommandLine(s.command)
	if err != nil {
		return err
	}
	action := "disable"
	if enabled {
		action = "enable"
	}
	params := windows.ComposeCommandLine(append([]string{"-startup-action", action}, args[1:]...))
	info := shellExecuteInfo{
		Mask:       0x00000040 | 0x00000400, // SEE_MASK_NOCLOSEPROCESS | SEE_MASK_FLAG_NO_UI
		Verb:       windows.StringToUTF16Ptr("runas"),
		File:       windows.StringToUTF16Ptr(args[0]),
		Parameters: windows.StringToUTF16Ptr(params),
		Show:       windows.SW_HIDE,
	}
	info.Size = uint32(unsafe.Sizeof(info))
	ok, _, callErr := windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW").Call(uintptr(unsafe.Pointer(&info)))
	if ok == 0 {
		return fmt.Errorf("administrator approval for boot startup: %w", callErr)
	}
	defer windows.CloseHandle(info.Process)
	if _, err := windows.WaitForSingleObject(info.Process, windows.INFINITE); err != nil {
		return err
	}
	var code uint32
	if err := windows.GetExitCodeProcess(info.Process, &code); err != nil {
		return err
	}
	if code != 0 {
		return fmt.Errorf("boot startup setup failed (exit %d); run urdp as administrator to see the error", code)
	}
	return nil
}
