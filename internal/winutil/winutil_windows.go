//go:build windows

package winutil

import (
	"os/exec"
	"syscall"
	"unsafe"
)

const createNoWindow = 0x08000000

var (
	user32       = syscall.NewLazyDLL("user32.dll")
	procMessageW = user32.NewProc("MessageBoxW")

	kernel32 = syscall.NewLazyDLL("kernel32.dll")
	psapi    = syscall.NewLazyDLL("psapi.dll")
	procOpenProcess          = kernel32.NewProc("OpenProcess")
	procCloseHandle          = kernel32.NewProc("CloseHandle")
	procGetProcessMemoryInfo = psapi.NewProc("GetProcessMemoryInfo")
)

type processMemoryCountersEx struct {
	Cb                        uint32
	PageFaultCount            uint32
	PeakWorkingSetSize        uintptr
	WorkingSetSize            uintptr
	QuotaPeakPagedPoolUsage   uintptr
	QuotaPagedPoolUsage       uintptr
	QuotaPeakNonPagedPoolUsage uintptr
	QuotaNonPagedPoolUsage    uintptr
	PagefileUsage             uintptr
	PeakPagefileUsage         uintptr
	PrivateUsage              uintptr
}

func WorkingSetBytes(pid int) uint64 {
	const (
		processQueryInformation = 0x0400
		processVMRead           = 0x0010
	)
	h, _, _ := procOpenProcess.Call(processQueryInformation|processVMRead, 0, uintptr(pid))
	if h == 0 {
		return 0
	}
	defer procCloseHandle.Call(h)
	var pmc processMemoryCountersEx
	pmc.Cb = uint32(unsafe.Sizeof(pmc))
	r, _, _ := procGetProcessMemoryInfo.Call(h, uintptr(unsafe.Pointer(&pmc)), uintptr(pmc.Cb))
	if r == 0 {
		return 0
	}
	return uint64(pmc.WorkingSetSize)
}

func Hide(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{
		HideWindow:    true,
		CreationFlags: createNoWindow,
	}
}

func RunHidden(name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	Hide(cmd)
	return cmd.CombinedOutput()
}

func OpenBrowser(url string) {
	cmd := exec.Command("rundll32.exe", "url.dll,FileProtocolHandler", url)
	Hide(cmd)
	_ = cmd.Start()
}

func MessageBox(title, text string) {
	t, _ := syscall.UTF16PtrFromString(text)
	c, _ := syscall.UTF16PtrFromString(title)
	const mbOK = 0x00000000
	const mbIconWarning = 0x00000030
	procMessageW.Call(0,
		uintptr(unsafe.Pointer(t)),
		uintptr(unsafe.Pointer(c)),
		uintptr(mbOK|mbIconWarning))
}
