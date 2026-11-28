package main

import (
	"strings"
	"testing"
	"time"
)

func TestQuitReason(t *testing.T) {
	t.Cleanup(resetQuitReason)
	const none = "reason not recorded"

	t.Run("nothing recorded", func(t *testing.T) {
		resetQuitReason()
		if got := quitReasonText(); got != none {
			t.Fatalf("reason = %q", got)
		}
	})
	t.Run("explicit reason beats a later WM_DESTROY", func(t *testing.T) {
		resetQuitReason()
		setQuitReason("Quit in the tray menu")
		noteQuitMessage(0, wmDestroy, 0, 0)
		if got := quitReasonText(); got != "Quit in the tray menu" {
			t.Fatalf("reason = %q", got)
		}
	})
	t.Run("recent WM_CLOSE explains a quit", func(t *testing.T) {
		resetQuitReason()
		noteQuitMessage(0, wmClose, 0, 0)
		if got := quitReasonText(); !strings.Contains(got, "WM_CLOSE") {
			t.Fatalf("reason = %q", got)
		}
	})
	t.Run("old WM_CLOSE (window hidden to tray) doesn't", func(t *testing.T) {
		resetQuitReason()
		noteQuitFallback("Windows sent WM_CLOSE", time.Now().Add(-time.Minute))
		if got := quitReasonText(); got != none {
			t.Fatalf("reason = %q", got)
		}
	})
	t.Run("cancelled end of session clears it", func(t *testing.T) {
		resetQuitReason()
		noteQuitMessage(0, wmQueryEndSession, 1, endSessionLogoff)
		if got := quitReasonText(); !strings.Contains(got, "sign-out") {
			t.Fatalf("reason = %q", got)
		}
		noteQuitMessage(0, wmEndSession, 0, endSessionLogoff) // wParam 0: cancelled
		if got := quitReasonText(); got != none {
			t.Fatalf("reason after cancel = %q", got)
		}
	})
	t.Run("Restart Manager", func(t *testing.T) {
		resetQuitReason()
		noteQuitMessage(0, wmEndSession, 1, endSessionCloseApp)
		if got := quitReasonText(); !strings.Contains(got, "installer or update") {
			t.Fatalf("reason = %q", got)
		}
	})
	t.Run("never handles the message", func(t *testing.T) {
		if _, handled := noteQuitMessage(0, wmClose, 0, 0); handled {
			t.Fatal("handled")
		}
	})
}
