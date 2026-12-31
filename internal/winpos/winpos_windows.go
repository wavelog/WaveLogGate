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
)

var (
	user32                       = syscall.NewLazyDLL("user32.dll")
	procEnumWindows              = user32.NewProc("EnumWindows")
	procGetClassName             = user32.NewProc("GetClassNameW")
	procGetWindowThreadProcessID = user32.NewProc("GetWindowThreadProcessId")
	procIsWindowVisible          = user32.NewProc("IsWindowVisible")
	procGetWindowPlacement       = user32.NewProc("GetWindowPlacement")
	procSetWindowPlacement       = user32.NewProc("SetWindowPlacement")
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

// Get returns the current placement of the main window. For a maximized or
// minimized window the position and size are those of its restored state.
func Get() (*config.WindowPlacement, error) {
	hwnd, err := findMainWindow()
	if err != nil {
		return nil, err
	}

	var wp windowPlacement
	wp.Length = uint32(unsafe.Sizeof(wp))
	if ok, _, callErr := procGetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp))); ok == 0 {
		return nil, fmt.Errorf("GetWindowPlacement: %w", callErr)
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
// still hidden. The caller handles Maximized. Windows itself moves the window
// back into view if the saved position is completely off-screen, e.g. because a
// monitor was unplugged.
func Set(p config.WindowPlacement) error {
	if p.Width <= 0 || p.Height <= 0 {
		return fmt.Errorf("invalid window size %dx%d", p.Width, p.Height)
	}
	hwnd, err := findMainWindow()
	if err != nil {
		return err
	}

	wp := windowPlacement{
		ShowCmd: swHide,
		NormalPosition: rect{
			Left:   int32(p.X),
			Top:    int32(p.Y),
			Right:  int32(p.X + p.Width),
			Bottom: int32(p.Y + p.Height),
		},
	}
	wp.Length = uint32(unsafe.Sizeof(wp))
	if visible, _, _ := procIsWindowVisible.Call(hwnd); visible != 0 {
		wp.ShowCmd = swShowNormal
	}

	// Moving to a monitor with a different DPI makes Windows rescale the window
	// (WM_DPICHANGED). The second call runs on the target monitor already and
	// sets the exact saved size.
	for i := 0; i < 2; i++ {
		if ok, _, callErr := procSetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp))); ok == 0 {
			return fmt.Errorf("SetWindowPlacement: %w", callErr)
		}
	}
	return nil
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
