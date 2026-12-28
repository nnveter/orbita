package main

// Agents of a release are signed with a key that never lies on Main, so
// whoever gets hold of Main cannot make devices run a file of their own.
// The public half is built in: -ldflags "-X main.releaseKey=…". A build
// without it (from source, for development) trusts the digest Main names.

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
)

// releaseKey is the public key, base64.
var releaseKey string

const (
	signatureHeader = "X-Orbita-Signature"
	signatureFile   = "agents.sig" // next to the agents: digest -> signature
)

func signedText(platform, digest string) []byte {
	return []byte("orbita agent\n" + platform + "\n" + digest)
}

func checkSignature(public, platform, digest, signature string) error {
	if public == "" {
		return nil
	}
	key, err := base64.StdEncoding.DecodeString(public)
	sig, err2 := base64.StdEncoding.DecodeString(signature)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return errors.New("в агент встроен некорректный ключ проверки обновлений")
	}
	if signature == "" {
		return errors.New("обновление не подписано ключом выпуска")
	}
	if err2 != nil || !ed25519.Verify(key, signedText(platform, digest), sig) {
		return errors.New("подпись обновления неверна")
	}
	return nil
}

// agentSignature finds the signature of the agent Main serves.
func agentSignature(platform string) string {
	digest := agentDigest(platform)
	for _, d := range agentDirs() {
		b, err := os.ReadFile(filepath.Join(d, signatureFile))
		var all map[string]string
		if err == nil && json.Unmarshal(b, &all) == nil && all[digest] != "" {
			return all[digest]
		}
	}
	return ""
}

func releaseSigner() (ed25519.PrivateKey, error) {
	seed, err := base64.StdEncoding.DecodeString(os.Getenv("ORBITA_RELEASE_KEY"))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("ORBITA_RELEASE_KEY: the private key from cluster release-key")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func signAgents(dir string, key ed25519.PrivateKey) (int, error) {
	out := map[string]string{}
	for platform, name := range agentFiles {
		b, err := os.ReadFile(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		sum := digest(b)
		out[sum] = base64.StdEncoding.EncodeToString(ed25519.Sign(key, signedText(platform, sum)))
	}
	if len(out) == 0 {
		return 0, errors.New("no agents in " + dir)
	}
	b, _ := json.MarshalIndent(out, "", " ")
	return len(out), os.WriteFile(filepath.Join(dir, signatureFile), append(b, '\n'), 0o644)
}

func releaseCLI(cmd string, args []string) {
	if cmd == "release-key" {
		public, private, err := ed25519.GenerateKey(nil)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("ORBITA_RELEASE_KEY=%s\nORBITA_RELEASE_PUBLIC_KEY=%s\n", base64.StdEncoding.EncodeToString(private.Seed()), base64.StdEncoding.EncodeToString(public))
		return
	}
	if len(args) != 1 {
		log.Fatal("cluster sign-agents FOLDER, with the private key in ORBITA_RELEASE_KEY")
	}
	key, err := releaseSigner()
	if err != nil {
		log.Fatal(err)
	}
	if public := base64.StdEncoding.EncodeToString(key.Public().(ed25519.PublicKey)); releaseKey != "" && public != releaseKey {
		log.Fatal("the private key does not belong to the public key built into the agents")
	}
	n, err := signAgents(args[0], key)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("signed agents:", n)
}

// agentDirs are the folders where Main looks for agents.
func agentDirs() []string {
	dirs := []string{os.Getenv("ORBITA_AGENT_DIR"), "/opt/orbita", "bin"}
	if exe, _ := os.Executable(); exe != "" {
		dirs = append(dirs, filepath.Dir(exe), filepath.Join(filepath.Dir(exe), "bin"))
	}
	return slices.DeleteFunc(dirs, func(d string) bool { return d == "" })
}
