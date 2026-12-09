package account

import (
	"testing"
	"time"
)

// A registration message is the account service's own form, and the example
// key's signature over it is pinned.
func TestRegistrationMessageIsTheServiceForm(t *testing.T) {
	const want = "0G account key\naccount: 01938a8e-0000-7000-8000-000000000001\nprincipal: 01938a8e-0000-7000-8000-000000000002\nnonce: 7f3a9c1e5b2d4f6a8c0e2b4d6f8a0c2e"
	got := RegistrationMessage("01938a8e-0000-7000-8000-000000000001", "01938a8e-0000-7000-8000-000000000002", "7f3a9c1e5b2d4f6a8c0e2b4d6f8a0c2e")
	if got != want {
		t.Fatalf("RegistrationMessage = %q, want %q", got, want)
	}
	sig, err := Sign(testKey, got)
	if err != nil {
		t.Fatal(err)
	}
	if pinned := "0x8f0640341879a5f50cd95940a60e42c342691c6d352f0b1e4a4edd7f63ee96c43601e8a0a849b929c19eaa97f900c34a5768abf7c4348f88cb53fdce1f9b174c1b"; sig != pinned {
		t.Errorf("Sign = %s, want %s", sig, pinned)
	}
}

// A sign-in message is EIP-4361's exact form with no optional field: the
// address checksummed, the statement, and Issued At in UTC whole seconds
// whatever the zone and fraction it was given in.
func TestSignInMessageIsTheVector(t *testing.T) {
	issued := time.Date(2027, 1, 15, 16, 0, 0, 500_000_000, time.FixedZone("UTC+8", 8*3600))
	got := SignInMessage("console.example", testAddr, "https://console.example", 16602, "7f3a9c1e5b2d4f6a8c0e2b4d6f8a0c2e", issued)
	const want = "console.example wants you to sign in with your Ethereum account:\n" +
		"0x2c7536E3605D9C16a7a3D7b1898e529396a65c23\n\n" +
		"Sign in to the 0G account service to register a storage key.\n\n" +
		"URI: https://console.example\nVersion: 1\nChain ID: 16602\n" +
		"Nonce: 7f3a9c1e5b2d4f6a8c0e2b4d6f8a0c2e\nIssued At: 2027-01-15T08:00:00Z"
	if got != want {
		t.Fatalf("SignInMessage = %q, want %q", got, want)
	}
	sig, err := Sign(testKey, got)
	if err != nil {
		t.Fatal(err)
	}
	if pinned := "0x6a8b8f82c9a3b7092765c22f0ddeb1ee30e2949009d43f3482c1ed7fcfac09db0ced49218efb81fa49ee794f35c62f20cbf73a2f16a10a01b5045b2ed5fe37f01b"; sig != pinned {
		t.Errorf("Sign = %s, want %s", sig, pinned)
	}
}
