package trust

import (
	"encoding/base64"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
)

func TestVerifyRawCommitSignatureFIDO2(t *testing.T) {
	// Real sk-ssh-ed25519@openssh.com (FIDO2 YubiKey) signed commit from charts/.
	const rawCommitB64 = "dHJlZSA4YTZmZTBlMzA4MTBjM2FlOGIzZjk4NGU0MjM0YmM0NmQyMmI0MzkyCnBhcmVudCBmZTRmYmQ0YjcxYThiYzNlNGE1NTkwNjYzN2QyZjc4ZWFkNWMyNzc4CmF1dGhvciBSZW7DqSBKb2NodW0gPHJlbmVAam9jaHVtLmRldj4gMTc5NjY4NDc5MCArMDEwMApjb21taXR0ZXIgUmVuw6kgSm9jaHVtIDxyZW5lQGpvY2h1bS5kZXY+IDE3OTY2ODQ3OTAgKzAxMDAKZ3Bnc2lnIC0tLS0tQkVHSU4gU1NIIFNJR05BVFVSRS0tLS0tCiBVMU5JVTBsSEFBQUFBUUFBQUVvQUFBQWFjMnN0YzNOb0xXVmtNalUxTVRsQWIzQmxibk56YUM1amIyMEFBQUFnWVBEWk1YCiBISU1IQ2NIa0ZTbEk5aWh5bjY4cmFWaTdGRE1jY3AwVEtqS05rQUFBQUVjM05vT2dBQUFBTm5hWFFBQUFBQUFBQUFCbk5vCiBZVFV4TWdBQUFHY0FBQUFhYzJzdGMzTm9MV1ZrTWpVMU1UbEFiM0JsYm5OemFDNWpiMjBBQUFCQVFDeUtnc0dPUG82RGJICiBaL1NQdmtqYlJwRzRlcFNvemRLeUlmNzBRaEhNaWxtVzJyS0hWUTg3cFU1eStoc1MzazlIY1FVR1djVE5SSFZGUDA0a1lVCiBCd0VBQUJIcgogLS0tLS1FTkQgU1NIIFNJR05BVFVSRS0tLS0tCgphcHBzKHBlbnBvdCk6IEFkZCBjaGFydHMgd2l0aCBAaW5pdAoKU2lnbmVkLW9mZi1ieTogUmVuw6kgSm9jaHVtIDxyZW5lQGpvY2h1bS5kZXY+Cg=="
	const expectedPubLine = "sk-ssh-ed25519@openssh.com AAAAGnNrLXNzaC1lZDI1NTE5QG9wZW5zc2guY29tAAAAIGDw2TFxyDBwnB5BUpSPYocp+vK2lYuxQzHHKdEyoyjZAAAABHNzaDo= r3j0@w2020-id_ed25519_sk"

	raw, err := base64.StdEncoding.DecodeString(rawCommitB64)
	require.NoError(t, err)

	expectedSigner, err := ParseSigner("jochumdev/yubikey-1.pub", []byte(expectedPubLine))
	require.NoError(t, err)

	pubKey, committerTime, err := verifyRawCommitSignature(raw)
	require.NoError(t, err)
	require.Equal(t, expectedSigner.Fingerprint, ssh.FingerprintSHA256(pubKey))
	require.Equal(t, time.Unix(1796684790, 0).UTC(), committerTime)
}
