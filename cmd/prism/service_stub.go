//go:build !linux && !darwin

package main

import "fmt"

func isServiceManaged() bool { return false }

func serviceStale() serviceStaleness { return serviceStaleness{} }

func serviceStart() error { return fmt.Errorf("service management not available on this platform") }

func serviceStop() error { return fmt.Errorf("service management not available on this platform") }

func serviceIsActive() bool { return false }

func journalFollow() error { return fmt.Errorf("journal not available on this platform") }

func cmdInstall(args []string) error {
	if wantsHelp(args) {
		return printCommandHelp("install")
	}
	if err := noArgs("install", args); err != nil {
		return err
	}
	return fmt.Errorf("service installation is only supported on Linux (systemd) and macOS (LaunchAgent)")
}

func cmdUninstall(args []string) error {
	if wantsHelp(args) {
		return printCommandHelp("uninstall")
	}
	if err := noArgs("uninstall", args); err != nil {
		return err
	}
	return fmt.Errorf("service installation is only supported on Linux (systemd) and macOS (LaunchAgent)")
}

func serviceManagedLabel() string { return "" }

func supervisedByServiceManager() bool { return false }

func restartForUpgrade(func(error)) error {
	return fmt.Errorf("service management not available on this platform")
}

func serviceDefinitionProgram() string { return "" }
