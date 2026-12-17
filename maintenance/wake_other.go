//go:build !linux

package main

import "errors"

func wakeCommand([]string) error { return errors.New("maintenance subscriptions require Linux") }
