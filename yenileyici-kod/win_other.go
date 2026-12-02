//go:build !windows

package main

import (
	"os"
	"path/filepath"
)

// Linux-da yalnız testlər üçün: reyestr əvəzinə fayl
func regSetHost(jsonPath string) error {
	return os.WriteFile(filepath.Join(appDir, "reg-host.txt"), []byte(jsonPath), 0o644)
}
func removeOldTask() bool   { return false }
func setClipboard(s string) {}
func openChromeExtensions() {}
