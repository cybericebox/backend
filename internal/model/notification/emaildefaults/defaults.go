package emaildefaults

// StartupSeeded are the template types created at daemon start from these defaults instead of by
// a migration (see app.seedNotificationDefaults). Database tests that compare the migrated rows
// with the defaults skip them.
var StartupSeeded = map[string]bool{"email_changed": true, "google_link_code": true, "recovery_code_used": true,
	"second_factor_confirmation": true, "second_factor_added": true, "second_factor_removed": true, "second_factor_reset": true}

// All returns the default templates of lang, one per notification type.
func All(lang Lang) []Template {
	if lang == EN {
		return enTemplates()
	}
	return ukTemplates()
}
