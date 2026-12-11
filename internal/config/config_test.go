package config

import "testing"

func TestValidateRequiresJWTSecret(t *testing.T) {
	c := Defaults
	if err := validate(c); err == nil {
		t.Error("validate accepted an empty JWT secret")
	}

	c.jwtSecret = "a-secret-that-is-long-enough-for-hs256!!"
	if err := validate(c); err != nil {
		t.Errorf("validate rejected a valid config: %v", err)
	}
}
