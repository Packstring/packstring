package main

import (
	"strings"
	"testing"
)

func TestQuitReasonFromWindowsMessages(t *testing.T) {
	t.Cleanup(func() { setQuitReason("") })
	setQuitReason("")
	if got := quitReasonText(); got != "reason not recorded" {
		t.Fatalf("empty reason = %q", got)
	}
	noteQuitMessage(0, wmEndSession, 0, endSessionLogoff) // wParam 0: not ending
	if got := quitReasonText(); got != "reason not recorded" {
		t.Fatalf("a cancelled end of session was recorded: %q", got)
	}
	noteQuitMessage(0, wmEndSession, 1, endSessionCloseApp)
	if got := quitReasonText(); !strings.Contains(got, "installer or update") {
		t.Fatalf("Restart Manager reason = %q", got)
	}
	noteQuitMessage(0, wmClose, 0, 0)
	if got := quitReasonText(); !strings.Contains(got, "WM_CLOSE") {
		t.Fatalf("WM_CLOSE reason = %q", got)
	}
	if _, handled := noteQuitMessage(0, wmClose, 0, 0); handled {
		t.Fatal("the interceptor must never handle the message")
	}
}
