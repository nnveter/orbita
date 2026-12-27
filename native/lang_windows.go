package main

import "syscall"

var getUILanguage = syscall.NewLazyDLL("kernel32.dll").NewProc("GetUserDefaultUILanguage")

// userLanguage is the language of Windows; its low ten bits name it.
func userLanguage() string {
	id, _, _ := getUILanguage.Call()
	return map[uintptr]string{0x07: "de", 0x09: "en", 0x0a: "es", 0x0c: "fr", 0x10: "it", 0x11: "ja", 0x12: "ko", 0x15: "pl", 0x16: "pt", 0x19: "ru", 0x1f: "tr", 0x22: "uk", 0x04: "zh"}[id&0x3ff]
}
