package signing

import (
	"strings"
	"testing"
)

func TestSignatureIsBoundToEnvAndKey(t *testing.T) {
	privPEM, pubPEM, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, _ := ParsePrivate(privPEM)
	pub, _ := ParsePublic(pubPEM)
	d := Digest([]byte("x"))
	sig := Sign(priv, "prod", "edge/a", d)
	if !Verify(pub, "prod", "edge/a", d, sig) {
		t.Fatal("valid signature refused")
	}
	if Verify(pub, "staging", "edge/a", d, sig) || Verify(pub, "prod", "edge/b", d, sig) || Verify(pub, "prod", "edge/a", Digest([]byte("y")), sig) {
		t.Fatal("signature accepted for something else")
	}
}

func TestValidDigest(t *testing.T) {
	if !ValidDigest(Digest(nil)) {
		t.Fatal("real digest refused")
	}
	for _, s := range []string{"", "../../etc/passwd", strings.ToUpper(Digest(nil)), Digest(nil)[:62]} {
		if ValidDigest(s) {
			t.Errorf("%q accepted", s)
		}
	}
}
