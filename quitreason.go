package main

import (
	"fmt"
	"strings"
	"sync"
)

// quitReason records why Packstring is shutting down, for the "Packstring
// quit" log line. The last caller wins: each quit path sets it just before
// quitting, so an earlier, harmless message can't take the blame.
var quitReason struct {
	sync.Mutex
	text string
}

func setQuitReason(text string) {
	quitReason.Lock()
	quitReason.text = text
	quitReason.Unlock()
}

func quitReasonText() string {
	quitReason.Lock()
	defer quitReason.Unlock()
	if quitReason.text == "" {
		return "reason not recorded"
	}
	return quitReason.text
}

// Window messages that end the app (Wails quits on WM_CLOSE, WM_DESTROY and
// WM_ENDSESSION to its main-thread window).
const (
	wmDestroy         = 0x0002
	wmClose           = 0x0010
	wmQueryEndSession = 0x0011
	wmEndSession      = 0x0016

	endSessionCloseApp = 0x00000001 // Restart Manager wants the file
	endSessionCritical = 0x40000000
	endSessionLogoff   = 0x80000000
)

// noteQuitMessage is the Windows WndProcInterceptor. It only records; it
// never handles the message.
func noteQuitMessage(_ uintptr, msg uint32, wParam, lParam uintptr) (uintptr, bool) {
	switch msg {
	case wmClose:
		setQuitReason("Windows sent WM_CLOSE (another program asked Packstring to close)")
	case wmDestroy:
		setQuitReason("the app window was destroyed (WM_DESTROY)")
	case wmQueryEndSession, wmEndSession:
		if msg == wmEndSession && wParam == 0 {
			return 0, false // the session isn't ending after all
		}
		setQuitReason("Windows is ending the session (" + endSessionCause(lParam) + ")")
	}
	return 0, false
}

func endSessionCause(lParam uintptr) string {
	var causes []string
	if lParam&endSessionCloseApp != 0 {
		causes = append(causes, "an installer or update needs Packstring's files closed")
	}
	if lParam&endSessionCritical != 0 {
		causes = append(causes, "forced")
	}
	if lParam&endSessionLogoff != 0 {
		causes = append(causes, "sign-out")
	}
	if len(causes) == 0 {
		return fmt.Sprintf("shutdown or restart, flags 0x%x", lParam)
	}
	return strings.Join(causes, ", ")
}
