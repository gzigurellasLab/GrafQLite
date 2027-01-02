package boltserver

import (
	"slices"
	"strings"
)

// notificationFilter says which notifications a client wants. A transaction
// takes what it does not say from the connection.
type notificationFilter struct {
	severity any // the least one, such as "WARNING", or "OFF"
	disabled any // a list of categories
}

// asks reads a filter from the metadata of a message.
func (f notificationFilter) asks(metadata any) notificationFilter {
	asked, _ := metadata.(map[string]any)
	if severity, ok := asked["notifications_minimum_severity"].(string); ok {
		f.severity = severity
	}
	// Bolt 5.6 has a new name for it.
	for _, name := range []string{"notifications_disabled_categories", "notifications_disabled_classifications"} {
		if disabled, ok := asked[name].([]any); ok {
			f.disabled = disabled
		}
	}
	return f
}

// wanted returns the notifications that fit to the filter.
func (f notificationFilter) wanted(statuses []any) []any {
	severity, _ := f.severity.(string)
	disabled, _ := f.disabled.([]any)
	return slices.DeleteFunc(statuses, func(status any) bool {
		fields, _ := status.(map[string]any)
		record, _ := fields["diagnostic_record"].(map[string]any)
		switch {
		case strings.EqualFold(severity, "OFF"),
			strings.EqualFold(severity, "WARNING") && record["_severity"] != "WARNING":
			return true
		}
		return slices.ContainsFunc(disabled, func(name any) bool {
			category, _ := name.(string)
			return record["_classification"] == strings.ToUpper(category)
		})
	})
}
