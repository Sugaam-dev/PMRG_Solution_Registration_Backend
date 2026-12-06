package identity

import (
	"testing"
	"time"
)

func TestRevocationCache(t *testing.T) {
	rc := newRevocationCache()
	now := time.Now().UTC()

	if rc.isRevoked("sub-1", "sess-1", now) {
		t.Fatal("expected clean subject/session initially")
	}

	rc.revokeSession("sess-1", 5*time.Minute)
	if !rc.isRevoked("sub-1", "sess-1", now.Add(time.Minute)) {
		t.Fatal("expected revoked session to block token regardless of iat")
	}
	if rc.isRevoked("sub-1", "sess-2", now) {
		t.Fatal("did not expect unrelated session to be blocked")
	}

	rc.revokeSubject("sub-2", 5*time.Minute)
	if !rc.isRevoked("sub-2", "sess-x", now) {
		t.Fatal("expected token issued before/at revocation to be rejected")
	}
	if rc.isRevoked("sub-2", "sess-new", now.Add(5*time.Second)) {
		t.Fatal("expected token issued strictly after revocation timestamp to pass")
	}
}
