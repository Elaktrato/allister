package auth

import (
	"errors"
	"testing"
)

func TestInviteStatusTexts(t *testing.T) {
	for st, want := range map[InviteStatus]string{
		InviteValid: "valid", InviteUnknown: "unknown", InviteExpired: "expired",
		InviteUsed: "used", InviteCancelled: "cancelled", InviteStatus(99): "unknown",
	} {
		if got := st.String(); got != want {
			t.Errorf("%d.String() = %q, want %q", int(st), got, want)
		}
		err := error(&InviteError{Status: st})
		if !errors.Is(err, ErrInviteInvalid) || err.Error() != "auth: invite not usable: "+want {
			t.Errorf("InviteError(%d) = %q", int(st), err.Error())
		}
	}
}
