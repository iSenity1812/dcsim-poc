//go:build windows

package main

import (
	"golang.org/x/sys/windows/registry"
	"strings"
)

func virtualMachine() bool {
	key, err := registry.OpenKey(registry.LOCAL_MACHINE, `HARDWARE\DESCRIPTION\System\BIOS`, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	for _, name := range []string{"SystemProductName", "SystemManufacturer"} {
		value, _, err := key.GetStringValue(name)
		if err != nil {
			continue
		}
		value = strings.ToLower(value)
		for _, marker := range []string{"kvm", "qemu", "vmware", "virtualbox", "virtual machine", "hyper-v", "xen", "parallels"} {
			if strings.Contains(value, marker) {
				return true
			}
		}
	}
	return false
}
