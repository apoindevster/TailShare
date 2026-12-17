package main

import (
	"errors"
	"fmt"
)

type serviceInfo struct {
	Installed, Running, Enabled bool
	unavailable                 bool
}

func service(args []string) (string, error) {
	if len(args) < 1 || len(args) > 2 || len(args) == 2 && (args[1] != "--now" || args[0] != "enable" && args[0] != "disable") {
		return "", errors.New("use service install, enable [--now], disable [--now], start, stop, restart, status or uninstall")
	}
	switch args[0] {
	case "install", "uninstall", "enable", "disable", "start", "stop", "restart":
		return platformService(args)
	case "status":
		info, err := serviceStatus()
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Installed: %t\nRunning: %t\nStart at login: %t", info.Installed, info.Running, info.Enabled), nil
	}
	return "", errors.New("unknown service action")
}
