package kusoApi

import "github.com/go-resty/resty/v2"

// TOTPStatus is GET /api/users/profile/totp.
func (k *KusoClient) TOTPStatus() (*resty.Response, error) {
	return k.client.Get("/api/users/profile/totp")
}

// TOTPEnroll starts a two-factor enrolment and returns its secret.
func (k *KusoClient) TOTPEnroll(password string) (*resty.Response, error) {
	k.client.SetBody(map[string]string{"password": password})
	return k.client.Post("/api/users/profile/totp/enroll")
}

// TOTPConfirm turns the enrolment on and returns the recovery codes.
func (k *KusoClient) TOTPConfirm(code string) (*resty.Response, error) {
	k.client.SetBody(map[string]string{"code": code})
	return k.client.Post("/api/users/profile/totp/confirm")
}

// TOTPRecoveryCodes replaces the recovery codes.
func (k *KusoClient) TOTPRecoveryCodes(code string) (*resty.Response, error) {
	k.client.SetBody(map[string]string{"code": code})
	return k.client.Post("/api/users/profile/totp/recovery-codes")
}

// TOTPDisable turns the caller's two-factor login off.
func (k *KusoClient) TOTPDisable(password, code string) (*resty.Response, error) {
	k.client.SetBody(map[string]string{"password": password, "code": code})
	return k.client.Post("/api/users/profile/totp/disable")
}

// ResetUserTOTP removes another user's second factor (admin).
func (k *KusoClient) ResetUserTOTP(id string) (*resty.Response, error) {
	return k.client.Delete("/api/users/id/" + esc(id) + "/totp")
}
