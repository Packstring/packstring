package langateway

import (
	"fmt"
	"strings"
)

// FormatSchedulerEvent keeps scheduler messages identical in GUI and service mode.
func FormatSchedulerEvent(event SchedulerEvent) string {
	switch event.Kind {
	case "hold":
		return fmt.Sprintf("LAN scheduler holding %s while %s is in flight", event.Model, event.WaitingFor)
	case "switch":
		message := fmt.Sprintf("LAN scheduler switched to %s", event.Model)
		if len(event.Unloading) > 0 {
			message += ", unloading " + strings.Join(event.Unloading, ", ")
		}
		return message
	default:
		return ""
	}
}
