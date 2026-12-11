package main

import (
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/backupwithfriends/bwf/internal/tray"
)

// balloonNotifier shows a balloon (a toast on Windows 10 and 11) on the
// tray's own icon with Shell_NotifyIconW. fyne.io/systray v1.12.2 has no
// call for it, so this relies on its internals: its window's class is
// "SystrayClass" and its icon's id is 100 (systray_windows.go).
// TestSystrayVersionPinned fails when the library changes.
type balloonNotifier struct{}

func newNotifier(*slog.Logger) tray.Notifier { return balloonNotifier{} }

const (
	systrayClass  = "SystrayClass"
	systrayIconID = 100

	nimModify            = 0x1
	nifInfo              = 0x10
	niifInfo             = 0x1
	niifUser             = 0x4
	niifLargeIcon        = 0x20
	niifRespectQuietTime = 0x80

	imageIcon     = 1
	lrDefaultSize = 0x40
	appIconID     = 1 // the icon group in rsrc_windows_*.syso
)

// notifyIconData is NOTIFYICONDATAW in full (976 bytes on 64-bit
// Windows), with uTimeout and uVersion as the one union they are.
type notifyIconData struct {
	Size             uint32
	Wnd              windows.HWND
	ID               uint32
	Flags            uint32
	CallbackMessage  uint32
	Icon             windows.Handle
	Tip              [128]uint16
	State, StateMask uint32
	Info             [256]uint16
	TimeoutOrVersion uint32
	InfoTitle        [64]uint16
	InfoFlags        uint32
	GuidItem         windows.GUID
	BalloonIcon      windows.Handle
}

var (
	user32            = windows.NewLazySystemDLL("user32.dll")
	shell32           = windows.NewLazySystemDLL("shell32.dll")
	procFindWindowExW = user32.NewProc("FindWindowExW")
	procShellNotify   = shell32.NewProc("Shell_NotifyIconW")
	procLoadImageW    = user32.NewProc("LoadImageW")
)

// appIcon is bwf's icon at the system's large icon size, from this
// program's resources (gen_winres.go), for the notification's body; 0 if
// it cannot be loaded.
var appIcon = sync.OnceValue(func() windows.Handle {
	if procLoadImageW.Find() != nil {
		return 0
	}
	var mod windows.Handle
	if windows.GetModuleHandleEx(0, nil, &mod) != nil {
		return 0
	}
	h, _, _ := procLoadImageW.Call(uintptr(mod), appIconID, imageIcon, 0, 0, lrDefaultSize)
	return windows.Handle(h)
})

// trayWindow is this process's top-level window of the library's class.
func trayWindow() (windows.HWND, error) {
	class, err := windows.UTF16PtrFromString(systrayClass)
	if err != nil {
		return 0, err
	}
	pid := windows.GetCurrentProcessId()
	var after uintptr
	for range 1000 {
		h, _, _ := procFindWindowExW.Call(0, after, uintptr(unsafe.Pointer(class)), 0)
		if h == 0 {
			break
		}
		var owner uint32
		if _, err := windows.GetWindowThreadProcessId(windows.HWND(h), &owner); err == nil && owner == pid {
			return windows.HWND(h), nil
		}
		after = h
	}
	return 0, errors.New("the tray icon's window was not found")
}

func (balloonNotifier) Notify(title, body string) error {
	if err := procShellNotify.Find(); err != nil {
		return err
	}
	wnd, err := trayWindow()
	if err != nil {
		return err
	}
	var nid notifyIconData
	nid.Size = uint32(unsafe.Sizeof(nid))
	nid.Wnd = wnd
	nid.ID = systrayIconID
	nid.Flags = nifInfo
	copy(nid.Info[:len(nid.Info)-1], utf16Cut(body, len(nid.Info)-1))
	copy(nid.InfoTitle[:len(nid.InfoTitle)-1], utf16Cut(title, len(nid.InfoTitle)-1))
	nid.InfoFlags = niifInfo | niifRespectQuietTime
	if icon := appIcon(); icon != 0 {
		nid.InfoFlags = niifUser | niifLargeIcon | niifRespectQuietTime
		nid.BalloonIcon = icon
	}
	if r, _, err := procShellNotify.Call(nimModify, uintptr(unsafe.Pointer(&nid))); r == 0 {
		return fmt.Errorf("Shell_NotifyIconW: %w", err)
	}
	return nil
}
