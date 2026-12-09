//go:build !windows

package main

import (
	"os"
	"strings"
)

func virtualMachine() bool {
	for _, path := range []string{"/sys/class/dmi/id/product_name", "/sys/class/dmi/id/sys_vendor", "/sys/hypervisor/type"} {
		data, err := os.ReadFile(path)
		if err == nil && virtualMachineName(string(data)) {
			return true
		}
	}
	return false
}
func virtualMachineName(value string) bool {
	value = strings.ToLower(value)
	for _, marker := range []string{"kvm", "qemu", "vmware", "virtualbox", "virtual machine", "hyper-v", "xen", "bhyve", "parallels", "bochs"} {
		if strings.Contains(value, marker) {
			return true
		}
	}
	return false
}
