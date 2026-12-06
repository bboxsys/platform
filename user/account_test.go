package user

import (
	"testing"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
)

func TestAccountJetStreamLimits(t *testing.T) {
	operator, err := nkeys.CreateOperator()
	if err != nil {
		t.Fatal(err)
	}
	decode := func(token string) *jwt.AccountClaims {
		t.Helper()
		claims, err := jwt.DecodeAccountClaims(token)
		if err != nil {
			t.Fatal(err)
		}
		return claims
	}

	account, err := NewAccount(AccountConfig{Name: "tenant"}, operator)
	if err != nil {
		t.Fatal(err)
	}
	if claims := decode(account.Token); claims.Limits.JetStreamLimits != JetStreamLimits() {
		t.Fatalf("new account limits = %+v, want %+v", claims.Limits.JetStreamLimits, JetStreamLimits())
	}
	if changed, err := account.EnableJetStream(operator); err != nil || changed {
		t.Fatalf("EnableJetStream on an account with limits = %v, %v; want false, nil", changed, err)
	}

	sys, err := NewAccount(AccountConfig{Name: "SYS", NoJetStream: true}, operator)
	if err != nil {
		t.Fatal(err)
	}
	if decode(sys.Token).Limits.IsJSEnabled() {
		t.Fatal("NoJetStream account carries JetStream limits")
	}

	// An account issued without limits gets them once, signed by the operator.
	changed, err := sys.EnableJetStream(operator)
	if err != nil || !changed {
		t.Fatalf("EnableJetStream = %v, %v; want true, nil", changed, err)
	}
	claims := decode(sys.Token)
	if claims.Limits.JetStreamLimits != JetStreamLimits() || sys.Claims.Limits.JetStreamLimits != JetStreamLimits() {
		t.Fatal("EnableJetStream did not set the limits in the token and the claims")
	}
	operatorKey, _ := operator.PublicKey()
	if claims.Issuer != operatorKey {
		t.Fatalf("issuer = %s, want the operator", claims.Issuer)
	}
	token := sys.Token
	if changed, err := sys.EnableJetStream(operator); err != nil || changed || sys.Token != token {
		t.Fatal("a second EnableJetStream changed the account")
	}
}
