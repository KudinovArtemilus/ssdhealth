//go:build windows

package main

import (
	"os"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// osName читает версию Windows из реестра:
// HKLM\SOFTWARE\Microsoft\Windows NT\CurrentVersion.
// Функции реестра тоже есть в стандартном syscall — внешние пакеты не нужны.
func osName() string {
	path, _ := syscall.UTF16PtrFromString(`SOFTWARE\Microsoft\Windows NT\CurrentVersion`)
	var k syscall.Handle
	if err := syscall.RegOpenKeyEx(syscall.HKEY_LOCAL_MACHINE, path, 0, syscall.KEY_READ, &k); err != nil {
		return "Windows"
	}
	defer syscall.RegCloseKey(k)

	name := regString(k, "ProductName") // "Windows 10 Pro", "Windows 7 Professional"
	build := regString(k, "CurrentBuildNumber")

	// Известная странность: у Windows 11 в ProductName до сих пор "Windows 10".
	// Отличаем по номеру сборки (Windows 11 — от 22000).
	if n, err := strconv.Atoi(build); err == nil && n >= 22000 {
		name = strings.Replace(name, "Windows 10", "Windows 11", 1)
	}

	parts := []string{name}
	if v := regString(k, "DisplayVersion"); v != "" { // "22H2" (Win10 20H2+)
		parts = append(parts, v)
	} else if v := regString(k, "CSDVersion"); v != "" { // "Service Pack 1" (Win7)
		parts = append(parts, v)
	}
	if build != "" {
		parts = append(parts, "сборка "+build)
	}
	parts = append(parts, osBits())
	return strings.Join(parts, ", ")
}

// osBits — разрядность самой Windows (не нашей программы: 32-битный exe
// на 64-битной системе видит PROCESSOR_ARCHITEW6432).
func osBits() string {
	if os.Getenv("PROCESSOR_ARCHITEW6432") != "" ||
		strings.EqualFold(os.Getenv("PROCESSOR_ARCHITECTURE"), "AMD64") ||
		strings.EqualFold(os.Getenv("PROCESSOR_ARCHITECTURE"), "ARM64") {
		return "64-bit"
	}
	return "32-bit"
}

// regString читает строковое значение (REG_SZ). Сначала узнаём размер,
// потом читаем в буфер []uint16 — Windows хранит строки в UTF-16.
func regString(k syscall.Handle, name string) string {
	n, _ := syscall.UTF16PtrFromString(name)
	var typ, size uint32
	if err := syscall.RegQueryValueEx(k, n, nil, &typ, nil, &size); err != nil || size == 0 {
		return ""
	}
	if typ != syscall.REG_SZ && typ != syscall.REG_EXPAND_SZ {
		return ""
	}
	buf := make([]uint16, size/2+1)
	// unsafe нужен только здесь: API ждёт *byte, а у нас []uint16.
	if err := syscall.RegQueryValueEx(k, n, nil, &typ, (*byte)(unsafe.Pointer(&buf[0])), &size); err != nil {
		return ""
	}
	return syscall.UTF16ToString(buf)
}
