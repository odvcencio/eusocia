//go:build !unix

package main

func signalRunProcess(pid int) (bool, error) { return false, nil }
