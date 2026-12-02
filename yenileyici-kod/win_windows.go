package main

import (
	"os/exec"
	"syscall"
	"unsafe"
)

var (
	advapi32          = syscall.NewLazyDLL("advapi32.dll")
	pRegCreateKeyExW  = advapi32.NewProc("RegCreateKeyExW")
	pRegSetValueExW   = advapi32.NewProc("RegSetValueExW")
	pRegCloseKey      = advapi32.NewProc("RegCloseKey")
	user32            = syscall.NewLazyDLL("user32.dll")
	kernel32          = syscall.NewLazyDLL("kernel32.dll")
	pOpenClipboard    = user32.NewProc("OpenClipboard")
	pCloseClipboard   = user32.NewProc("CloseClipboard")
	pEmptyClipboard   = user32.NewProc("EmptyClipboard")
	pSetClipboardData = user32.NewProc("SetClipboardData")
	pGlobalAlloc      = kernel32.NewProc("GlobalAlloc")
	pGlobalLock       = kernel32.NewProc("GlobalLock")
	pGlobalUnlock     = kernel32.NewProc("GlobalUnlock")
	pRtlMoveMemory    = kernel32.NewProc("RtlMoveMemory")
)

const hkcu = 0x80000001

// HKCU\Software\Google\Chrome\NativeMessagingHosts\<ad> = json faylı (administrator hüququ lazım deyil)
func regSetHost(jsonPath string) error {
	key, _ := syscall.UTF16PtrFromString(`Software\Google\Chrome\NativeMessagingHosts\` + HostName)
	var h syscall.Handle
	var disp uint32
	r, _, _ := pRegCreateKeyExW.Call(hkcu, uintptr(unsafe.Pointer(key)), 0, 0, 0, 0x20006 /*KEY_WRITE*/, 0, uintptr(unsafe.Pointer(&h)), uintptr(unsafe.Pointer(&disp)))
	if r != 0 {
		return syscall.Errno(r)
	}
	defer pRegCloseKey.Call(uintptr(h))
	val, _ := syscall.UTF16FromString(jsonPath)
	r, _, _ = pRegSetValueExW.Call(uintptr(h), 0, 0, 1 /*REG_SZ*/, uintptr(unsafe.Pointer(&val[0])), uintptr(len(val)*2))
	if r != 0 {
		return syscall.Errno(r)
	}
	return nil
}

func hidden(cmd *exec.Cmd) *exec.Cmd {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000 /*CREATE_NO_WINDOW*/}
	return cmd
}

// Köhnə PowerShell tapşırığını silir; silindisə true
func removeOldTask() bool {
	if hidden(exec.Command("schtasks", "/Query", "/TN", TaskName)).Run() != nil {
		return false
	}
	return hidden(exec.Command("schtasks", "/Delete", "/TN", TaskName, "/F")).Run() == nil
}

func setClipboard(s string) {
	u, err := syscall.UTF16FromString(s)
	if err != nil {
		return
	}
	if r, _, _ := pOpenClipboard.Call(0); r == 0 {
		return
	}
	defer pCloseClipboard.Call()
	pEmptyClipboard.Call()
	hMem, _, _ := pGlobalAlloc.Call(0x0002 /*GMEM_MOVEABLE*/, uintptr(len(u)*2))
	if hMem == 0 {
		return
	}
	p, _, _ := pGlobalLock.Call(hMem)
	if p == 0 {
		return
	}
	pRtlMoveMemory.Call(p, uintptr(unsafe.Pointer(&u[0])), uintptr(len(u)*2))
	pGlobalUnlock.Call(hMem)
	pSetClipboardData.Call(13 /*CF_UNICODETEXT*/, hMem)
}

func openChromeExtensions() {
	_ = hidden(exec.Command("cmd", "/c", "start", "", "chrome", "chrome://extensions")).Start()
}
