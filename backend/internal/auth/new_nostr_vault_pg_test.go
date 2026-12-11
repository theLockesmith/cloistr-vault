package auth

import (
	"encoding/hex"
	"testing"

	"github.com/btcsuite/btcd/btcec/v2"
	btcschnorr "github.com/btcsuite/btcd/btcec/v2/schnorr"
	"github.com/coldforge/vault/internal/testutil/pgtest"
)

// An account first seen through a Nostr extension starts with the same stored
// vault as one first seen through the Cloistr signer: nothing. It used to start
// with "[]", which the web app refused to open.
//
// Skipped unless VAULT_TEST_PG_DSN is set; see internal/testutil/pgtest.
func TestNewNostrAccountStartsWithNoVaultData(t *testing.T) {
	captureLogs(t) // provisioning logs, and tests start with no logger
	db := pgtest.FreshDB(t)
	a := NewAuthService(db.DB, nil)
	a.SetOrigin(testOrigin) // sign-in events must name the site (!184)
	newKey := func() (*btcec.PrivateKey, string) {
		k, err := btcec.NewPrivateKey()
		if err != nil {
			t.Fatal(err)
		}
		return k, hex.EncodeToString(btcschnorr.SerializePubKey(k.PubKey()))
	}
	stored := func(userID interface{}) string {
		var data []byte
		if err := db.QueryRow(`SELECT encrypted_data FROM vaults WHERE user_id = $1`, userID).Scan(&data); err != nil {
			t.Fatal(err)
		}
		return string(data)
	}

	key, pub := newKey()
	ch, err := a.GenerateNostrChallengePublic(pub)
	if err != nil {
		t.Fatal(err)
	}
	viaExtension, _, err := a.AuthenticateWithNostr(pub, makeTestEvent(t, key, ch.Value))
	if err != nil {
		t.Fatal(err)
	}
	_, pub2 := newKey()
	viaSigner, err := a.FindOrProvisionByNostrPubkey(pub2)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := stored(viaExtension.ID), stored(viaSigner.ID); got != want || got != "" {
		t.Errorf("extension account stores %q, signer account %q, want both empty", got, want)
	}
}
