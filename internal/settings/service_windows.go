package settings

import (
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/svc"
)

var (
	bootService   = flag.Bool("boot-service", false, "internal Windows boot service")
	bootWorker    = flag.Bool("boot-worker", false, "internal Windows console worker")
	startupAction = flag.String("startup-action", "", "internal elevated boot startup setup")
)

// StartupCommand is called after flag.Parse, before initializing the server.
func StartupCommand() (bool, error) {
	if *startupAction != "" {
		if *startupAction != "enable" && *startupAction != "disable" {
			return true, errors.New("invalid startup action")
		}
		if !windows.GetCurrentProcessToken().IsElevated() {
			return true, errors.New("boot startup setup requires administrator rights")
		}
		config := flag.Lookup("config").Value.String()
		startup, err := PlatformStartup(config)
		if err != nil {
			return true, err
		}
		return true, startup.(*windowsStartup).setService(*startupAction == "enable")
	}
	if !*bootService && !*bootWorker {
		return false, nil
	}
	// SCM has no terminal. Keep diagnostics from both supervisor and worker.
	dir := filepath.Join(os.Getenv("ProgramData"), "urdp")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return true, err
	}
	out, err := os.OpenFile(filepath.Join(dir, "startup.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return true, err
	}
	log.SetOutput(out)
	if *bootWorker {
		return false, nil
	}
	defer out.Close()
	return true, svc.Run(serviceName, &consoleService{})
}

type consoleService struct{}

func (*consoleService) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	job, err := consoleJob()
	if err != nil {
		log.Printf("boot service job: %v", err)
		return false, 1
	}
	defer windows.CloseHandle(job)
	if err := enableSessionPrivilege(); err != nil {
		log.Printf("boot service privilege: %v", err)
		return false, 1
	}
	current := svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	status <- current
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	var process windows.Handle
	var session uint32
	stopWorker := func() {
		if process != 0 {
			windows.TerminateProcess(process, 0)
			windows.WaitForSingleObject(process, 5000)
			windows.CloseHandle(process)
			process = 0
		}
	}
	defer stopWorker()
	for {
		active := windows.WTSGetActiveConsoleSessionId()
		if process != 0 {
			wait, err := windows.WaitForSingleObject(process, 0)
			if active != session || err != nil || wait == windows.WAIT_OBJECT_0 {
				stopWorker()
			}
		}
		// No console may exist during early boot or a session transition.
		if process == 0 && active != 0xffffffff {
			process, err = startConsoleWorker(active, job)
			if err != nil {
				log.Printf("start console session %d: %v", active, err)
			} else {
				session = active
				log.Printf("started urdp in console session %d", session)
			}
		}
		select {
		case request := <-requests:
			switch request.Cmd {
			case svc.Interrogate:
				status <- current
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				return false, 0
			}
		case <-ticker.C:
		}
	}
}

func enableSessionPrivilege() error {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &token); err != nil {
		return err
	}
	defer token.Close()
	privileges := windows.Tokenprivileges{PrivilegeCount: 1}
	if err := windows.LookupPrivilegeValue(nil, windows.StringToUTF16Ptr("SeTcbPrivilege"), &privileges.Privileges[0].Luid); err != nil {
		return err
	}
	privileges.Privileges[0].Attributes = windows.SE_PRIVILEGE_ENABLED
	return windows.AdjustTokenPrivileges(token, false, &privileges, 0, nil, nil)
}

func consoleJob() (windows.Handle, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return 0, err
	}
	limits := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	if err != nil {
		windows.CloseHandle(job)
		return 0, err
	}
	return job, nil
}

func startConsoleWorker(session uint32, job windows.Handle) (windows.Handle, error) {
	var source, token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY, &source); err != nil {
		return 0, err
	}
	defer source.Close()
	if err := windows.DuplicateTokenEx(source, windows.TOKEN_ALL_ACCESS, nil, windows.SecurityImpersonation, windows.TokenPrimary, &token); err != nil {
		return 0, err
	}
	defer token.Close()
	if err := windows.SetTokenInformation(token, windows.TokenSessionId, (*byte)(unsafe.Pointer(&session)), uint32(unsafe.Sizeof(session))); err != nil {
		return 0, err
	}
	exe, err := os.Executable()
	if err != nil {
		return 0, err
	}
	command := startupCommand(exe, os.Args[1:], flag.Lookup("config").Value.String()) + " -boot-worker"
	commandLine, err := windows.UTF16PtrFromString(command)
	if err != nil {
		return 0, err
	}
	info := windows.StartupInfo{Desktop: windows.StringToUTF16Ptr(`winsta0\default`)}
	info.Cb = uint32(unsafe.Sizeof(info))
	var process windows.ProcessInformation
	// Suspend until assigned to the job so even a service crash cannot leave
	// an orphaned server holding the HTTP port.
	if err := windows.CreateProcessAsUser(token, windows.StringToUTF16Ptr(exe), commandLine, nil, nil, false, windows.CREATE_SUSPENDED|windows.CREATE_NO_WINDOW, nil, windows.StringToUTF16Ptr(filepath.Dir(exe)), &info, &process); err != nil {
		return 0, fmt.Errorf("create console worker: %w", err)
	}
	defer windows.CloseHandle(process.Thread)
	if err := windows.AssignProcessToJobObject(job, process.Process); err != nil {
		windows.TerminateProcess(process.Process, 1)
		windows.CloseHandle(process.Process)
		return 0, err
	}
	if _, err := windows.ResumeThread(process.Thread); err != nil {
		windows.TerminateProcess(process.Process, 1)
		windows.CloseHandle(process.Process)
		return 0, err
	}
	return process.Process, nil
}
