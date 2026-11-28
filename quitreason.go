package main

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

// quitReason records why Packstring is shutting down, for the "Packstring
// quit" log line. Explicit quit paths (the tray menu, the installer's
// relaunch) set the reason directly and always win. Windows messages are only
// a fallback, and only if the quit follows them closely: WM_CLOSE also
// arrives when the window is hidden to the tray, and WM_DESTROY during any
// normal shutdown, so an old one mustn't take the blame.
var quitReason struct {
	sync.Mutex
	explicit   string
	fallback   string
	fallbackAt time.Time
}

// fallbackWindow is how recent a Windows message must be to explain a quit.
const fallbackWindow = 10 * time.Second

func setQuitReason(text string) {
	quitReason.Lock()
	quitReason.explicit = text
	quitReason.Unlock()
}

func noteQuitFallback(text string, at time.Time) {
	quitReason.Lock()
	quitReason.fallback, quitReason.fallbackAt = text, at
	quitReason.Unlock()
}

func clearQuitFallback() {
	quitReason.Lock()
	quitReason.fallback, quitReason.fallbackAt = "", time.Time{}
	quitReason.Unlock()
}

func resetQuitReason() {
	setQuitReason("")
	clearQuitFallback()
}

func quitReasonText() string { return quitReasonAt(time.Now()) }

func quitReasonAt(now time.Time) string {
	quitReason.Lock()
	defer quitReason.Unlock()
	if quitReason.explicit != "" {
		return quitReason.explicit
	}
	if quitReason.fallback != "" && now.Sub(quitReason.fallbackAt) <= fallbackWindow {
		return quitReason.fallback
	}
	return "reason not recorded"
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
	now := time.Now()
	switch msg {
	case wmClose:
		noteQuitFallback("Windows sent WM_CLOSE (another program asked Packstring to close)", now)
	case wmDestroy:
		noteQuitFallback("the app window was destroyed (WM_DESTROY)", now)
	case wmQueryEndSession, wmEndSession:
		if msg == wmEndSession && wParam == 0 {
			clearQuitFallback() // the end of session was cancelled
			return 0, false
		}
		noteQuitFallback("Windows is ending the session ("+endSessionCause(lParam)+")", now)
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
