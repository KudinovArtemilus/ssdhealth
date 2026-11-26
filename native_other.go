//go:build !windows

package main

import "errors"

// На других ОС прямого чтения нет — main.go перейдёт на smartctl.
func nativeScan() ([]nativeDrive, error) {
	return nil, errors.New("прямое чтение SMART реализовано только для Windows")
}
