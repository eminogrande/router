package paymentedge

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4/ecdsa"
	"golang.org/x/crypto/sha3"
)

type ContractVerifier interface {
	ValidSignature(ctx context.Context, address string, digest, signature []byte) (bool, error)
}

func keccak256(b []byte) []byte {
	h := sha3.NewLegacyKeccak256()
	_, _ = h.Write(b)
	return h.Sum(nil)
}

func checksumAddress(address string) string {
	digits := []byte(address[2:])
	hash := hex.EncodeToString(keccak256(digits))
	for i, c := range digits {
		if c >= 'a' && c <= 'f' && hash[i] >= '8' {
			digits[i] = c - 'a' + 'A'
		}
	}
	return "0x" + string(digits)
}

func signInMessage(origin, address string, now time.Time, ttl time.Duration) string {
	return fmt.Sprintf("%s wants you to sign in with your Ethereum account:\n%s\n\nView my confirmed 402 Router payments. No transaction or spending approval.\n\nURI: %s/ui/account\nVersion: 1\nChain ID: 8453\nNonce: %s\nIssued At: %s\nExpiration Time: %s",
		strings.TrimPrefix(origin, "https://"), checksumAddress(address), origin, rand.Text(), now.Format(time.RFC3339), now.Add(ttl).Format(time.RFC3339))
}

func personalDigest(message string) []byte {
	return keccak256([]byte(fmt.Sprintf("\x19Ethereum Signed Message:\n%d%s", len(message), message)))
}

func verifyWallet(ctx context.Context, contracts ContractVerifier, challenge walletLogin, signature []byte) (bool, error) {
	digest := personalDigest(challenge.message)
	if len(signature) == 65 {
		v := signature[64]
		if v == 0 || v == 1 {
			v += 27
		}
		if v == 27 || v == 28 {
			key, _, err := ecdsa.RecoverCompact(append([]byte{v}, signature[:64]...), digest)
			if err == nil {
				address := keccak256(key.SerializeUncompressed()[1:])[12:]
				if "0x"+hex.EncodeToString(address) == challenge.address {
					return true, nil
				}
			}
		}
	}
	if contracts == nil {
		return false, nil
	}
	return contracts.ValidSignature(ctx, challenge.address, digest, signature)
}
