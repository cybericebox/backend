package notificationTypes

import (
	"encoding/json"
)

type NotificationType string
type NotificationChannel string

const (
	NotificationChannelInApp NotificationChannel = "in_app"
	NotificationChannelEmail NotificationChannel = "email"
)

const (
	NotificationTypeEmailConfirmation    NotificationType = "email_confirmation"
	NotificationTypeFlagAccepted         NotificationType = "flag_accepted"
	NotificationTypeContinueRegistration NotificationType = "continue_registration"
	NotificationTypePasswordReset        NotificationType = "password_reset"
	NotificationTypeUserInvitation       NotificationType = "user_invitation"
	NotificationTypeAccountExists        NotificationType = "account_exists"
	// NotificationTypeEmailChanged is the security notice to the OLD address
	// after the account email was changed (and Google unlinked).
	NotificationTypeEmailChanged NotificationType = "email_changed"
	// NotificationTypeGoogleLinkCode carries the one-time code that confirms linking a Google account to this one.
	NotificationTypeGoogleLinkCode NotificationType = "google_link_code"
	// NotificationTypeRecoveryCodeUsed is the security notice that a recovery code signed in to the account.
	NotificationTypeRecoveryCodeUsed NotificationType = "recovery_code_used"
	// NotificationTypeSecondFactorConfirmation carries the one-time link that confirms the first second factor of a
	// platform super administrator from the mailbox of the account.
	NotificationTypeSecondFactorConfirmation NotificationType = "second_factor_confirmation"
	// NotificationTypeSecondFactorAdded, ...Removed and ...Reset are the security notices of a change of the second
	// factor: a factor was added, a factor was removed, the operator reset every factor (break-glass).
	NotificationTypeSecondFactorAdded   NotificationType = "second_factor_added"
	NotificationTypeSecondFactorRemoved NotificationType = "second_factor_removed"
	NotificationTypeSecondFactorReset   NotificationType = "second_factor_reset"
	// NotificationTypeAccountInactivityWarning warns an inactive account's
	// owner before the retention job deletes the account.
	NotificationTypeAccountInactivityWarning NotificationType = "account_inactivity_warning"
	// NotificationTypeBroadcast is a custom message an admin or an Event
	// manager composes and sends to a chosen audience.
	NotificationTypeBroadcast NotificationType = "broadcast"
)

type NotificationPayload interface {
	NotificationType() NotificationType
	NotificationChannels() []NotificationChannel
	Marshal() (json.RawMessage, error)
}
