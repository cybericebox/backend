package notificationPayloads

import (
	"encoding/json"

	notificationTypes "github.com/cybericebox/backend/internal/model/notification/types"
)

// SecondFactorConfirmationPayload carries the one-time link that confirms the first second factor of a platform
// super administrator from the mailbox of the account.
type SecondFactorConfirmationPayload struct {
	Name       string `var:"Name"       desc:"User name"                          default:"John Doe"`
	ConfirmURL string `var:"ConfirmURL" desc:"Confirmation link"                  default:"https://id.example.org/confirm-second-factor/?token=abc"`
	Minutes    string `var:"Minutes"    desc:"Minutes the link works"             default:"15"`
}

func (SecondFactorConfirmationPayload) NotificationType() notificationTypes.NotificationType {
	return notificationTypes.NotificationTypeSecondFactorConfirmation
}
func (SecondFactorConfirmationPayload) NotificationChannels() []notificationTypes.NotificationChannel {
	return []notificationTypes.NotificationChannel{notificationTypes.NotificationChannelEmail}
}
func (p SecondFactorConfirmationPayload) Marshal() (json.RawMessage, error) { return json.Marshal(p) }

// SecondFactorAddedPayload tells the owner that a second factor was added to the account.
type SecondFactorAddedPayload struct {
	Name        string `var:"Name"        desc:"User name"                       default:"John Doe"`
	SecurityURL string `var:"SecurityURL" desc:"Account security settings link"  default:"https://id.example.org/profile/"`
}

func (SecondFactorAddedPayload) NotificationType() notificationTypes.NotificationType {
	return notificationTypes.NotificationTypeSecondFactorAdded
}
func (SecondFactorAddedPayload) NotificationChannels() []notificationTypes.NotificationChannel {
	return []notificationTypes.NotificationChannel{notificationTypes.NotificationChannelEmail}
}
func (p SecondFactorAddedPayload) Marshal() (json.RawMessage, error) { return json.Marshal(p) }

// SecondFactorRemovedPayload tells the owner that a second factor was removed from the account.
type SecondFactorRemovedPayload struct {
	Name        string `var:"Name"        desc:"User name"                       default:"John Doe"`
	SecurityURL string `var:"SecurityURL" desc:"Account security settings link"  default:"https://id.example.org/profile/"`
}

func (SecondFactorRemovedPayload) NotificationType() notificationTypes.NotificationType {
	return notificationTypes.NotificationTypeSecondFactorRemoved
}
func (SecondFactorRemovedPayload) NotificationChannels() []notificationTypes.NotificationChannel {
	return []notificationTypes.NotificationChannel{notificationTypes.NotificationChannelEmail}
}
func (p SecondFactorRemovedPayload) Marshal() (json.RawMessage, error) { return json.Marshal(p) }

// SecondFactorResetPayload tells the owner that the operator removed every second factor of the account (break-glass).
type SecondFactorResetPayload struct {
	Name        string `var:"Name"        desc:"User name"                       default:"John Doe"`
	SecurityURL string `var:"SecurityURL" desc:"Account security settings link"  default:"https://id.example.org/profile/"`
}

func (SecondFactorResetPayload) NotificationType() notificationTypes.NotificationType {
	return notificationTypes.NotificationTypeSecondFactorReset
}
func (SecondFactorResetPayload) NotificationChannels() []notificationTypes.NotificationChannel {
	return []notificationTypes.NotificationChannel{notificationTypes.NotificationChannelEmail}
}
func (p SecondFactorResetPayload) Marshal() (json.RawMessage, error) { return json.Marshal(p) }

func init() {
	notificationTypes.Register(SecondFactorConfirmationPayload{})
	notificationTypes.Register(SecondFactorAddedPayload{})
	notificationTypes.Register(SecondFactorRemovedPayload{})
	notificationTypes.Register(SecondFactorResetPayload{})
}
