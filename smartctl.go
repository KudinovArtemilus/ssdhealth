package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// Биты exit-кода smartctl: 0 — ошибка командной строки, 1 — не удалось открыть
// устройство. Остальные биты (диск "failing", ошибки в логе и т.п.) —
// это информация о здоровье, а не сбой программы, JSON при этом валиден.
const fatalExitBits = 0x03

// findSmartctl ищет smartctl: явный путь → рядом с нашим exe → в PATH.
func findSmartctl(explicit string) (string, error) {
	if explicit != "" {
		if _, err := os.Stat(explicit); err != nil {
			return "", fmt.Errorf("smartctl не найден по пути %s: %w", explicit, err)
		}
		return explicit, nil
	}

	name := "smartctl"
	if runtime.GOOS == "windows" {
		name = "smartctl.exe"
	}

	if exe, err := os.Executable(); err == nil {
		candidate := filepath.Join(filepath.Dir(exe), name)
		if _, err := os.Stat(candidate); err == nil {
			return candidate, nil
		}
	}

	if p, err := exec.LookPath(name); err == nil {
		return p, nil
	}
	return "", errors.New("smartctl не найден: положите smartctl.exe рядом с программой или укажите -smartctl")
}

// runSmartctl запускает smartctl и возвращает stdout.
// Ненулевой exit-код не считается ошибкой, если не выставлены фатальные биты.
func runSmartctl(bin string, args ...string) ([]byte, error) {
	cmd := exec.Command(bin, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		if exitErr.ExitCode()&fatalExitBits != 0 && stdout.Len() == 0 {
			return nil, fmt.Errorf("smartctl %v: код %d: %s", args, exitErr.ExitCode(), stderr.String())
		}
		return stdout.Bytes(), nil // информационные биты — нормально
	}
	if err != nil {
		return nil, fmt.Errorf("запуск smartctl: %w", err)
	}
	return stdout.Bytes(), nil
}

// scanDevices — список дисков, которые smartctl смог открыть.
func scanDevices(bin string) ([]scanDevice, error) {
	out, err := runSmartctl(bin, "--scan-open", "-j")
	if err != nil {
		return nil, err
	}
	var res scanResult
	if err := json.Unmarshal(out, &res); err != nil {
		return nil, fmt.Errorf("разбор --scan-open: %w", err)
	}
	return res.Devices, nil
}

// readDevice — полный SMART-отчёт по одному диску.
func readDevice(bin string, dev scanDevice) (*driveReport, error) {
	args := []string{"-j", "-a"}
	if dev.Type != "" {
		args = append(args, "-d", dev.Type)
	}
	args = append(args, dev.Name)

	out, err := runSmartctl(bin, args...)
	if err != nil {
		return nil, err
	}
	return parseReport(out)
}

// parseReport вынесен отдельно, чтобы тестировать без настоящего smartctl.
func parseReport(data []byte) (*driveReport, error) {
	var r driveReport
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("разбор отчёта smartctl: %w", err)
	}
	if r.Smartctl.ExitStatus&fatalExitBits != 0 {
		msg := "не удалось прочитать устройство"
		if len(r.Smartctl.Messages) > 0 {
			msg = r.Smartctl.Messages[0].String
		}
		return &r, errors.New(msg)
	}
	return &r, nil
}
