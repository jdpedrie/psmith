package providerauth

import "context"

// VerifyIDTokenForTest checks a token without a nonce to compare, which is
// enough to reach the signature check.
func VerifyIDTokenForTest(m *Manager, token, clientID string) error {
	_, err := m.verifyIDToken(context.Background(), token, clientID, "")
	return err
}
