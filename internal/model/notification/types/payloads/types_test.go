package notificationPayloads_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	notificationTypes "github.com/cybericebox/backend/internal/model/notification/types"
	notificationPayloads "github.com/cybericebox/backend/internal/model/notification/types/payloads"
)

func TestEmailConfirmation_Channels(t *testing.T) {
	assert.Equal(
		t,
		[]notificationTypes.NotificationChannel{notificationTypes.NotificationChannelEmail},
		notificationPayloads.EmailConfirmationPayload{}.NotificationChannels(),
	)
}

func TestUserInvitationPayload(t *testing.T) {
	p := notificationPayloads.UserInvitationPayload{
		InviteURL: "https://example.org/setup/?token=abc",
	}
	assert.Equal(t, notificationTypes.NotificationTypeUserInvitation, p.NotificationType())
	assert.Equal(
		t,
		[]notificationTypes.NotificationChannel{notificationTypes.NotificationChannelEmail},
		p.NotificationChannels(),
	)
	_, err := p.Marshal()
	assert.NoError(t, err)
}

func TestAccountExistsPayload(t *testing.T) {
	p := notificationPayloads.AccountExistsPayload{Name: "Jane Doe"}
	assert.Equal(t, notificationTypes.NotificationTypeAccountExists, p.NotificationType())
	assert.Equal(
		t,
		[]notificationTypes.NotificationChannel{notificationTypes.NotificationChannelEmail},
		p.NotificationChannels(),
	)
	_, err := p.Marshal()
	assert.NoError(t, err)
}

func TestAccountInactivityWarningPayload(t *testing.T) {
	p := notificationPayloads.AccountInactivityWarningPayload{Name: "Jane", DeletionDate: "29.10.2026", SignInURL: "https://id.example.org/sign-in/"}
	assert.Equal(t, notificationTypes.NotificationTypeAccountInactivityWarning, p.NotificationType())
	assert.Equal(
		t,
		[]notificationTypes.NotificationChannel{notificationTypes.NotificationChannelEmail},
		p.NotificationChannels(),
	)
	raw, err := p.Marshal()
	assert.NoError(t, err)
	assert.JSONEq(t, `{"Name":"Jane","DeletionDate":"29.10.2026","SignInURL":"https://id.example.org/sign-in/"}`, string(raw))
}

func TestRecoveryCodeUsedPayload(t *testing.T) {
	p := notificationPayloads.RecoveryCodeUsedPayload{Name: "Jane", CodesLeft: "9", SecurityURL: "https://id.example.org/profile/"}
	assert.Equal(t, notificationTypes.NotificationTypeRecoveryCodeUsed, p.NotificationType())
	assert.Equal(
		t,
		[]notificationTypes.NotificationChannel{notificationTypes.NotificationChannelEmail},
		p.NotificationChannels(),
	)
	raw, err := p.Marshal()
	assert.NoError(t, err)
	assert.JSONEq(t, `{"Name":"Jane","CodesLeft":"9","SecurityURL":"https://id.example.org/profile/"}`, string(raw))
}

func TestSecondFactorPayloads(t *testing.T) {
	email := []notificationTypes.NotificationChannel{notificationTypes.NotificationChannelEmail}
	c := notificationPayloads.SecondFactorConfirmationPayload{Name: "Jane", ConfirmURL: "https://id.example.org/confirm-second-factor/?token=t", Minutes: "15"}
	assert.Equal(t, notificationTypes.NotificationTypeSecondFactorConfirmation, c.NotificationType())
	assert.Equal(t, email, c.NotificationChannels())
	raw, err := c.Marshal()
	assert.NoError(t, err)
	assert.JSONEq(t, `{"Name":"Jane","ConfirmURL":"https://id.example.org/confirm-second-factor/?token=t","Minutes":"15"}`, string(raw))

	for _, p := range []notificationTypes.NotificationPayload{
		notificationPayloads.SecondFactorAddedPayload{Name: "Jane", SecurityURL: "u"},
		notificationPayloads.SecondFactorRemovedPayload{Name: "Jane", SecurityURL: "u"},
		notificationPayloads.SecondFactorResetPayload{Name: "Jane", SecurityURL: "u"},
	} {
		assert.Equal(t, email, p.NotificationChannels())
		raw, err = p.Marshal()
		assert.NoError(t, err)
		assert.JSONEq(t, `{"Name":"Jane","SecurityURL":"u"}`, string(raw))
	}
}
