package main

import (
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	user32           = windows.NewLazySystemDLL("user32.dll")
	getLastInputInfo = user32.NewProc("GetLastInputInfo")
	shell32          = windows.NewLazySystemDLL("shell32.dll")
	notifyState      = shell32.NewProc("SHQueryUserNotificationState")
	kernel32         = windows.NewLazySystemDLL("kernel32.dll")
	getTickCount     = kernel32.NewProc("GetTickCount")
	powerStatus      = kernel32.NewProc("GetSystemPowerStatus")
)

func (s *senses) sense() {
	var session uint32
	if windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session) == nil && session == 0 {
		why := "агент запущен как служба и не видит сеанс пользователя"
		s.Unknown["idle"], s.Unknown["fullscreen"] = why, why
	} else {
		info := struct{ size, tick uint32 }{size: 8}
		if ok, _, _ := getLastInputInfo.Call(uintptr(unsafe.Pointer(&info))); ok != 0 {
			now, _, _ := getTickCount.Call()
			idle := int((uint32(now) - info.tick) / 1000)
			s.IdleSeconds = &idle
		} else {
			s.Unknown["idle"] = "Windows не сообщает время последнего ввода"
		}
		var state int32
		if hr, _, _ := notifyState.Call(uintptr(unsafe.Pointer(&state))); hr == 0 {
			// 2 busy (full screen), 3 full-screen Direct3D, 4 presentation.
			full := state == 2 || state == 3 || state == 4
			s.Fullscreen = &full
		} else {
			s.Unknown["fullscreen"] = "Windows не сообщает о полноэкранных программах"
		}
	}
	s.Unknown["cpuTemp"] = "Windows не отдаёт температуру процессора программам без драйвера"
	var power struct {
		AC, Battery, Percent, Flag byte
		Left, Full                 uint32
	}
	if ok, _, _ := powerStatus.Call(uintptr(unsafe.Pointer(&power))); ok != 0 && power.AC <= 1 {
		on := power.AC == 1
		s.Charging = &on
	} else {
		s.Unknown["charging"] = "Windows не сообщает об источнике питания"
	}
	s.Unknown["wifi"] = "тип сети определяется только на Android"
}
