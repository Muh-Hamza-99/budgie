package transport

import (
	"crypto/hmac"
	"fmt"
	"time"

	"budgie/internal/wa/wire"
	"budgie/internal/wa/xeddsa"
)

// VerifyServerCert verifies the WhatsApp Noise certificate chain (root -> intermediate -> leaf)
// and confirms the leaf public key matches the decrypted Noise server static key.
func VerifyServerCert(certRaw, serverStatic []byte, rootPub [32]byte, now time.Time) error {
	chain, err := wire.UnmarshalCertChain(certRaw)
	if err != nil {
		return fmt.Errorf("%w: unmarshal chain: %v", ErrInvalidCert, err)
	}
	if chain.Intermediate == nil || chain.Leaf == nil {
		return fmt.Errorf("%w: missing leaf or intermediate", ErrInvalidCert)
	}
	if len(chain.Intermediate.Signature) != 64 || len(chain.Leaf.Signature) != 64 {
		return fmt.Errorf("%w: invalid signature length", ErrInvalidCert)
	}

	var interSig, leafSig [64]byte
	copy(interSig[:], chain.Intermediate.Signature)
	copy(leafSig[:], chain.Leaf.Signature)

	if !xeddsa.Verify(rootPub, chain.Intermediate.Details, interSig) {
		return fmt.Errorf("%w: intermediate signature mismatch", ErrInvalidCert)
	}
	interDetails, err := wire.UnmarshalCertDetails(chain.Intermediate.Details)
	if err != nil {
		return fmt.Errorf("%w: unmarshal intermediate details: %v", ErrInvalidCert, err)
	}
	if interDetails.IssuerSerial != WACertIssuerSerial {
		return fmt.Errorf("%w: unexpected intermediate issuer serial %d", ErrInvalidCert, interDetails.IssuerSerial)
	}
	interPub, err := xeddsa.ParseKey32(interDetails.Key)
	if err != nil {
		return fmt.Errorf("%w: invalid intermediate pubkey", ErrInvalidCert)
	}
	if err := checkCertTime(interDetails, now); err != nil {
		return fmt.Errorf("%w: intermediate %v", ErrInvalidCert, err)
	}

	if !xeddsa.Verify(interPub, chain.Leaf.Details, leafSig) {
		return fmt.Errorf("%w: leaf signature mismatch", ErrInvalidCert)
	}
	leafDetails, err := wire.UnmarshalCertDetails(chain.Leaf.Details)
	if err != nil {
		return fmt.Errorf("%w: unmarshal leaf details: %v", ErrInvalidCert, err)
	}
	if leafDetails.IssuerSerial != interDetails.Serial {
		return fmt.Errorf("%w: leaf issuer serial %d != intermediate serial %d", ErrInvalidCert, leafDetails.IssuerSerial, interDetails.Serial)
	}
	if !hmac.Equal(leafDetails.Key, serverStatic) {
		return fmt.Errorf("%w: leaf key does not match server static key", ErrInvalidCert)
	}
	if err := checkCertTime(leafDetails, now); err != nil {
		return fmt.Errorf("%w: leaf %v", ErrInvalidCert, err)
	}
	return nil
}

func checkCertTime(d wire.CertDetails, now time.Time) error {
	if d.NotBefore > 0 && now.Before(time.Unix(int64(d.NotBefore), 0)) {
		return fmt.Errorf("not valid yet")
	}
	if d.NotAfter > 0 && now.After(time.Unix(int64(d.NotAfter), 0)) {
		return fmt.Errorf("expired")
	}
	return nil
}
