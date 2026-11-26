//go:build !windows

package main

import "runtime"

func osName() string {
	return runtime.GOOS + "/" + runtime.GOARCH
}
