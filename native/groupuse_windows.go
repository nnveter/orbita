package main

import (
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// jobs of running programs by the ID of their first process.
var groupJobs sync.Map

// groupUsage reads the job object of a program: CPU time of everything it
// started, also of what has ended, and the peak of its memory.
func groupUsage(pid int) (seconds, mib float64) {
	v, ok := groupJobs.Load(pid)
	if !ok {
		return 0, 0
	}
	job := v.(windows.Handle)
	var acc struct {
		User, Kernel, PeriodUser, PeriodKernel int64
		Faults, Total, Active, Ended           uint32
	}
	if windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&acc)), uint32(unsafe.Sizeof(acc)), nil) == nil {
		seconds = float64(acc.User+acc.Kernel) / 1e7
	}
	var ext windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	if windows.QueryInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&ext)), uint32(unsafe.Sizeof(ext)), nil) == nil {
		mib = float64(ext.PeakJobMemoryUsed) / (1 << 20)
	}
	return seconds, mib
}

// setCommandLine passes a shell command as it is: cmd.exe has its own rules
// for quotes.
func setCommandLine(cmd *exec.Cmd, line string) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CmdLine = `cmd /d /s /c "` + line + `"`
}
