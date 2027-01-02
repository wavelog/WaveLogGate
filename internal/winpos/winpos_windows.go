// Package winpos reads and restores the placement of the main window.
//
// The Wails runtime calls are not used for this: on Windows (v2.13)
// WindowGetPosition returns screen coordinates, while WindowSetPosition expects
// them relative to the current monitor's work area. The two do not round-trip
// on secondary monitors or with the taskbar docked at the top or left.
package winpos

import (
	"errors"
	"fmt"
	"os"
	"syscall"
	"unsafe"

	"waveloggate/internal/config"
)

// wailsWindowClass is the window class Wails registers by default.
const wailsWindowClass = "wailsWindow"

const (
	swHide          = 0
	swShowNormal    = 1
	swShowMinimized = 2
	swShowMaximized = 3

	wpfRestoreToMaximized = 0x2

	monitorDefaultToNearest = 2

	smCXSizeFrame    = 32
	smCXPaddedBorder = 92
)

var (
	user32                       = syscall.NewLazyDLL("user32.dll")
	procEnumWindows              = user32.NewProc("EnumWindows")
	procGetClassName             = user32.NewProc("GetClassNameW")
	procGetWindowThreadProcessID = user32.NewProc("GetWindowThreadProcessId")
	procIsWindowVisible          = user32.NewProc("IsWindowVisible")
	procGetWindowPlacement       = user32.NewProc("GetWindowPlacement")
	procSetWindowPlacement       = user32.NewProc("SetWindowPlacement")
	procMonitorFromRect          = user32.NewProc("MonitorFromRect")
	procGetMonitorInfo           = user32.NewProc("GetMonitorInfoW")
	procGetSystemMetrics         = user32.NewProc("GetSystemMetrics")
)

type point struct{ X, Y int32 }

type rect struct{ Left, Top, Right, Bottom int32 }

// windowPlacement mirrors the Win32 WINDOWPLACEMENT struct.
type windowPlacement struct {
	Length         uint32
	Flags          uint32
	ShowCmd        uint32
	MinPosition    point
	MaxPosition    point
	NormalPosition rect
}

// monitorInfo mirrors the Win32 MONITORINFO struct.
type monitorInfo struct {
	Size    uint32
	Monitor rect
	Work    rect
	Flags   uint32
}

// Get returns the current placement of the main window. For a maximized or
// minimized window the position and size are those of its restored state.
func Get() (*config.WindowPlacement, error) {
	hwnd, err := findMainWindow()
	if err != nil {
		return nil, err
	}

	wp, err := getPlacement(hwnd)
	if err != nil {
		return nil, err
	}

	r := wp.NormalPosition
	return &config.WindowPlacement{
		X:      int(r.Left),
		Y:      int(r.Top),
		Width:  int(r.Right - r.Left),
		Height: int(r.Bottom - r.Top),
		Maximized: wp.ShowCmd == swShowMaximized ||
			(wp.ShowCmd == swShowMinimized && wp.Flags&wpfRestoreToMaximized != 0),
	}, nil
}

// Set applies position and size to the main window without showing it if it is
// still hidden. The caller handles Maximized. The window is kept inside the work
// area of the nearest monitor, so it stays reachable if the monitor it was
// closed on is gone or its resolution changed.
func Set(p config.WindowPlacement) error {
	if p.Width <= 0 || p.Height <= 0 {
		return fmt.Errorf("invalid window size %dx%d", p.Width, p.Height)
	}
	hwnd, err := findMainWindow()
	if err != nil {
		return err
	}

	rc, err := clampToMonitor(rect{
		Left:   int32(p.X),
		Top:    int32(p.Y),
		Right:  int32(p.X + p.Width),
		Bottom: int32(p.Y + p.Height),
	})
	if err != nil {
		return err
	}

	wp := windowPlacement{ShowCmd: swHide, NormalPosition: rc}
	if visible, _, _ := procIsWindowVisible.Call(hwnd); visible != 0 {
		wp.ShowCmd = swShowNormal
	}

	// Moving to a monitor with a different DPI makes Windows rescale the window
	// (WM_DPICHANGED). The second call runs on the target monitor already and
	// sets the exact saved size.
	for i := 0; i < 2; i++ {
		if err := setPlacement(hwnd, &wp); err != nil {
			return err
		}
	}

	// The window may have become larger than requested: its minimum size grows
	// with the DPI of the monitor. Clamp the actual size once more.
	actual, err := getPlacement(hwnd)
	if err != nil {
		return err
	}
	rc, err = clampToMonitor(actual.NormalPosition)
	if err != nil || rc == actual.NormalPosition {
		return err
	}
	wp.NormalPosition = rc
	return setPlacement(hwnd, &wp)
}

func getPlacement(hwnd uintptr) (windowPlacement, error) {
	var wp windowPlacement
	wp.Length = uint32(unsafe.Sizeof(wp))
	if ok, _, callErr := procGetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp))); ok == 0 {
		return wp, fmt.Errorf("GetWindowPlacement: %w", callErr)
	}
	return wp, nil
}

func setPlacement(hwnd uintptr, wp *windowPlacement) error {
	wp.Length = uint32(unsafe.Sizeof(*wp))
	if ok, _, callErr := procSetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(wp))); ok == 0 {
		return fmt.Errorf("SetWindowPlacement: %w", callErr)
	}
	return nil
}

// clampToMonitor fits r into the work area of the nearest monitor.
func clampToMonitor(r rect) (rect, error) {
	// Never fails: MONITOR_DEFAULTTONEAREST always yields a monitor.
	monitor, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&r)), monitorDefaultToNearest)

	var mi monitorInfo
	mi.Size = uint32(unsafe.Sizeof(mi))
	if ok, _, callErr := procGetMonitorInfo.Call(monitor, uintptr(unsafe.Pointer(&mi))); ok == 0 {
		return rect{}, fmt.Errorf("GetMonitorInfo: %w", callErr)
	}

	// The window rect includes an invisible resize border at the left, right and
	// bottom. Allow for it, or windows flush with a screen edge would shift.
	frame, _, _ := procGetSystemMetrics.Call(smCXSizeFrame)
	padding, _, _ := procGetSystemMetrics.Call(smCXPaddedBorder)

	return clamp(r, placementArea(mi, int32(frame+padding))), nil
}

// placementArea returns the area a window may occupy, in the workspace
// coordinates used by WINDOWPLACEMENT. These are offset from screen coordinates
// by the space a taskbar takes at the top or left, so the work area starts at
// the monitor's origin.
func placementArea(mi monitorInfo, border int32) rect {
	return rect{
		Left:   mi.Monitor.Left - border,
		Top:    mi.Monitor.Top,
		Right:  mi.Monitor.Left + (mi.Work.Right - mi.Work.Left) + border,
		Bottom: mi.Monitor.Top + (mi.Work.Bottom - mi.Work.Top) + border,
	}
}

// clamp moves r into area and shrinks it if it is larger.
func clamp(r, area rect) rect {
	width := min(r.Right-r.Left, area.Right-area.Left)
	height := min(r.Bottom-r.Top, area.Bottom-area.Top)
	left := max(area.Left, min(r.Left, area.Right-width))
	top := max(area.Top, min(r.Top, area.Bottom-height))
	return rect{Left: left, Top: top, Right: left + width, Bottom: top + height}
}

// findMainWindow returns the handle of this process's Wails window. Matching on
// the process ID keeps a second running instance out of the way.
func findMainWindow() (uintptr, error) {
	pid := uint32(os.Getpid())
	var found uintptr

	cb := syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		var windowPID uint32
		procGetWindowThreadProcessID.Call(hwnd, uintptr(unsafe.Pointer(&windowPID))) //nolint:errcheck
		if windowPID != pid {
			return 1 // continue enumeration
		}
		var name [64]uint16
		procGetClassName.Call(hwnd, uintptr(unsafe.Pointer(&name[0])), uintptr(len(name))) //nolint:errcheck
		if syscall.UTF16ToString(name[:]) != wailsWindowClass {
			return 1
		}
		found = hwnd
		return 0 // stop
	})
	procEnumWindows.Call(cb, 0) //nolint:errcheck

	if found == 0 {
		return 0, errors.New("main window not found")
	}
	return found, nil
}
