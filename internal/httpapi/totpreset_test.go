package httpapi

import (
	"strings"
	"testing"
	"time"

	"github.com/pquerna/otp/totp"
)

// TestTOTPOffAndReset: turning the app off needs a current code; an admin
// resets it for a lost phone (audited, sessions end, the user is told).
func TestTOTPOffAndReset(t *testing.T) {
	fp := newFilesPanel(t)
	admin := fp.admin
	var bobUser struct{ ID string }
	if c := admin.do("POST", "/api/v1/users", map[string]string{
		"username": "bob", "role": "operator", "password": "bob's good password",
	}, &bobUser); c != 201 {
		t.Fatalf("create bob: %d", c)
	}
	bob := newClientLike(admin)
	if c := bob.do("POST", "/api/v1/auth/login", map[string]string{"username": "bob", "password": "bob's good password"}, nil); c != 200 {
		t.Fatalf("bob login: %d", c)
	}
	var en struct{ Secret string }
	bob.do("POST", "/api/v1/account/totp/begin", nil, &en)
	now := time.Now()
	code := func(d time.Duration) string { c, _ := totp.GenerateCode(en.Secret, now.Add(d)); return c }
	if c := bob.do("POST", "/api/v1/account/totp/enable", map[string]string{"code": code(0)}, nil); c != 204 {
		t.Fatalf("enable: %d", c)
	}

	// the password alone is no longer enough
	if c := bob.do("POST", "/api/v1/account/totp/disable", map[string]string{"password": "bob's good password"}, nil); c != 403 {
		t.Errorf("disable without code: %d", c)
	}
	if c := bob.do("POST", "/api/v1/account/totp/disable", map[string]string{"password": "bob's good password", "code": "000000"}, nil); c != 403 {
		t.Errorf("disable with a wrong code: %d", c)
	}
	if c := bob.do("POST", "/api/v1/account/totp/disable", map[string]string{"password": "wrong password", "code": code(30 * time.Second)}, nil); c != 403 {
		t.Errorf("disable with a wrong password: %d", c)
	}
	var me meResponse
	if bob.do("GET", "/api/v1/auth/me", nil, &me); !me.TOTP {
		t.Fatal("TOTP went off without a code")
	}

	// viewers and operators cannot reset; admins cannot reset themselves
	if c := bob.do("POST", "/api/v1/users/"+bobUser.ID+"/totp/reset", nil, nil); c != 403 {
		t.Errorf("operator reset: %d", c)
	}
	if c := fp.viewer.do("POST", "/api/v1/users/"+bobUser.ID+"/totp/reset", nil, nil); c != 403 {
		t.Errorf("viewer reset: %d", c)
	}
	var aliceMe meResponse
	admin.do("GET", "/api/v1/auth/me", nil, &aliceMe)
	if c := admin.do("POST", "/api/v1/users/"+aliceMe.User.ID+"/totp/reset", nil, nil); c != 409 {
		t.Errorf("self reset: %d", c)
	}
	if c := admin.do("POST", "/api/v1/users/nope/totp/reset", nil, nil); c != 404 {
		t.Errorf("unknown user: %d", c)
	}

	// the admin reset: bob is signed out, signs in with the password only and sees the notice
	var after userView
	if c := admin.do("POST", "/api/v1/users/"+bobUser.ID+"/totp/reset", nil, &after); c != 200 || after.TOTP {
		t.Fatalf("reset: %d %+v", c, after)
	}
	if c := admin.do("POST", "/api/v1/users/"+bobUser.ID+"/totp/reset", nil, nil); c != 409 {
		t.Errorf("second reset: %d", c)
	}
	if c := bob.do("GET", "/api/v1/auth/me", nil, nil); c != 401 {
		t.Errorf("bob's session survived the reset: %d", c)
	}
	var login meResponse
	if c := bob.do("POST", "/api/v1/auth/login", map[string]string{"username": "bob", "password": "bob's good password"}, &login); c != 200 || login.TOTP {
		t.Fatalf("login after reset: %d %+v", c, login)
	}
	if !strings.Contains(login.Notice, "Alice turned off your authenticator app") {
		t.Errorf("notice: %q", login.Notice)
	}
	if c := bob.do("POST", "/api/v1/account/notice/dismiss", nil, nil); c != 204 {
		t.Errorf("dismiss: %d", c)
	}
	if bob.do("GET", "/api/v1/auth/me", nil, &me); me.Notice != "" {
		t.Errorf("notice after dismiss: %q", me.Notice)
	}
	if acts, _ := fp.st.AuditActions(t.Context(), bobUser.ID); !strings.Contains(strings.Join(acts, " "), "user.totp_reset") {
		t.Errorf("not audited: %v", acts)
	}

	// with a fresh code the user turns it off themselves
	bob.do("POST", "/api/v1/account/totp/begin", nil, &en)
	now = time.Now()
	if c := bob.do("POST", "/api/v1/account/totp/enable", map[string]string{"code": code(0)}, nil); c != 204 {
		t.Fatalf("enable again: %d", c)
	}
	if c := bob.do("POST", "/api/v1/account/totp/disable", map[string]string{"password": "bob's good password", "code": code(0)}, nil); c != 403 {
		t.Errorf("replayed code accepted: %d", c)
	}
	if c := bob.do("POST", "/api/v1/account/totp/disable", map[string]string{"password": "bob's good password", "code": code(30 * time.Second)}, nil); c != 204 {
		t.Errorf("disable with a fresh code: %d", c)
	}
}
