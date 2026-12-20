package main

import (
	"golang.org/x/sys/windows"
	"runtime"
	"unsafe"
)

func capacity() (Resources, error) {
	var status struct {
		Length, Load                                                                     uint32
		TotalPhys, AvailPhys, TotalPage, AvailPage, TotalVirtual, AvailVirtual, Extended uint64
	}
	status.Length = uint32(unsafe.Sizeof(status))
	proc := windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalMemoryStatusEx")
	ok, _, err := proc.Call(uintptr(unsafe.Pointer(&status)))
	if ok == 0 {
		return Resources{}, err
	}
	return Resources{runtime.NumCPU(), int(status.TotalPhys >> 20)}, nil
}

// limit puts the agent and its programs into a job object, or updates the
// limits of that job when settings change in the panel.
func limit(r Resources) error {
	job := workerJob
	fresh := job == 0
	if fresh {
		var err error
		if job, err = windows.CreateJobObject(nil, nil); err != nil {
			return err
		}
		workerJob = job
	}
	var err error
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_JOB_MEMORY | windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	info.JobMemoryLimit = uintptr(r.MiB) << 20
	_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)))
	if err != nil {
		return err
	}
	const enable, hardCap = 1, 4
	rate := struct{ Flags, Rate uint32 }{enable | hardCap, uint32(10000 * r.CPU / runtime.NumCPU())}
	_, err = windows.SetInformationJobObject(job, windows.JobObjectCpuRateControlInformation, uintptr(unsafe.Pointer(&rate)), uint32(unsafe.Sizeof(rate)))
	if err != nil {
		return err
	}
	if !fresh {
		return nil
	}
	return windows.AssignProcessToJobObject(job, windows.CurrentProcess())
}
