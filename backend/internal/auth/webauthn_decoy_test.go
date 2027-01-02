package auth

import (
	"bytes"
	"fmt"
	"testing"
)

// Two replicas must offer the same made-up credential for an address.
func TestDecoyCredentials_SameOnEveryReplica(t *testing.T) {
	one, two, other := NewAuthService(nil, nil), NewAuthService(nil, nil), NewAuthService(nil, nil)
	one.SetDecoySecret("shared")
	two.SetDecoySecret("shared")
	other.SetDecoySecret("different")

	const email = "a@example.test"
	id := one.decoyCredentials(email)[0].ID
	if !bytes.Equal(id, two.decoyCredentials(email)[0].ID) {
		t.Error("replicas with one secret offer different credentials")
	}
	if bytes.Equal(id, other.decoyCredentials(email)[0].ID) {
		t.Error("the credential does not depend on the secret, so anybody can compute it")
	}
	if bytes.Equal(id, one.decoyCredentials("b@example.test")[0].ID) {
		t.Error("two addresses share a credential")
	}
	if one.loginSessionID(email) != two.loginSessionID(email) {
		t.Error("replicas cannot finish each other's sign-ins")
	}
}

// Some addresses must get two, or a longer list would always be a real one.
func TestDecoyCredentials_SomeAddressesGetTwo(t *testing.T) {
	a := NewAuthService(nil, nil)
	a.SetDecoySecret("shared")
	counts := map[int]int{}
	for i := 0; i < 400; i++ {
		counts[len(a.decoyCredentials(fmt.Sprintf("%d@example.test", i)))]++
	}
	if counts[1]+counts[2] != 400 || counts[2] < 50 || counts[2] > 150 {
		t.Errorf("addresses by number of credentials: %v, want about 300 with one and 100 with two", counts)
	}
}
