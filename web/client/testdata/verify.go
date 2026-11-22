//go:build ignore

// Cross-check the browser signature format against the hub's actual signed message.
package main

import (
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"github.com/afq984/noclip/internal/hub/auth"
	"math/big"
	"os"
)

func main() {
	var input struct {
		Fields         [4]string
		Sig, PublicKey string
	}
	if err := json.NewDecoder(os.Stdin).Decode(&input); err != nil {
		panic(err)
	}
	raw, err := base64.RawURLEncoding.DecodeString(input.PublicKey)
	if err != nil {
		panic(err)
	}
	key, err := x509.ParsePKIXPublicKey(raw)
	if err != nil {
		panic(err)
	}
	sig, err := base64.RawURLEncoding.DecodeString(input.Sig)
	if err != nil || len(sig) != 64 {
		panic("signature must be P1363")
	}
	f := input.Fields
	digest := sha256.Sum256(auth.Message(f[0], f[1], f[2], f[3]))
	if !ecdsa.Verify(key.(*ecdsa.PublicKey), digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		panic("signature rejected")
	}
	fmt.Println("verified")
}
