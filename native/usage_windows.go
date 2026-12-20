package main

import (
	"golang.org/x/sys/windows"
	"unsafe"
)

var workerJob windows.Handle

func sample() (float64, float64) {
	var a struct {
		User, Kernel, OtherUser, OtherKernel int64
		Faults, Total, Active, Terminated    uint32
	}
	var m struct{ Current, Peak uint64 }
	windows.QueryInformationJobObject(workerJob, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&a)), uint32(unsafe.Sizeof(a)), nil)
	// JobObjectMemoryUsageInformation reports current commit across the job.
	windows.QueryInformationJobObject(workerJob, 28, uintptr(unsafe.Pointer(&m)), uint32(unsafe.Sizeof(m)), nil)
	return float64(a.User+a.Kernel) / 1e7, float64(m.Current) / (1 << 20)
}
