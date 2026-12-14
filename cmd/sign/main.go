// treeclient-sign builds, signs and checks Tree Client update manifests.
//
// It is the only holder of the private key, and it only runs where that key is
// available: locally by the operator, or in the release workflow through the
// UPDATE_SIGNING_KEY secret. The launcher itself can only verify.
//
//	go run ./cmd/sign keygen -out .keys
//	go run ./cmd/sign manifest -exe TreeClient.exe -version 3.1.0 -notes-file NOTES.md -out update.json
//	go run ./cmd/sign sign -key-env UPDATE_SIGNING_KEY -in update.json -out update.json.sig
//	go run ./cmd/sign verify -in update.json -sig update.json.sig
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"treeclient/internal/updater"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	switch os.Args[1] {
	case "keygen":
		err = keygen(os.Args[2:])
	case "manifest":
		err = manifest(os.Args[2:])
	case "sign":
		err = sign(os.Args[2:])
	case "verify":
		err = verify(os.Args[2:])
	case "-h", "--help", "help":
		usage()
		return
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprint(os.Stderr, `treeclient-sign — Tree Client update manifest tool

  keygen   -out DIR
           writes DIR/update-signing.key (private seed, hex) and
           DIR/update-signing.pub, then prints the public key to embed.

  manifest -exe FILE [-installer FILE] [-bundle FILE] -version X.Y.Z [-tag vX.Y.Z]
           [-notes-file FILE] [-min-version X.Y.Z] [-channel stable] -out update.json
           fills in size + SHA-256 from the real files. -bundle is a zip of the
           assets folder (contents at the archive root) for releases that change
           the files beside the exe.

  sign     (-key FILE | -key-env NAME) -in update.json -out update.json.sig
           writes a detached Ed25519 signature, hex encoded.

  verify   [-pub HEX] -in update.json -sig update.json.sig
           exits 0 only if the signature matches the public key.
`)
}

func keygen(args []string) error {
	fs := flag.NewFlagSet("keygen", flag.ContinueOnError)
	out := fs.String("out", ".keys", "directory to write the key pair into")
	if err := fs.Parse(args); err != nil {
		return err
	}
	seed := make([]byte, ed25519.SeedSize)
	if _, err := rand.Read(seed); err != nil {
		return err
	}
	priv := ed25519.NewKeyFromSeed(seed)
	pub := priv.Public().(ed25519.PublicKey)

	if err := os.MkdirAll(*out, 0o700); err != nil {
		return err
	}
	keyPath := filepath.Join(*out, "update-signing.key")
	pubPath := filepath.Join(*out, "update-signing.pub")
	if err := os.WriteFile(keyPath, []byte(hex.EncodeToString(seed)+"\n"), 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(pubPath, []byte(hex.EncodeToString(pub)+"\n"), 0o644); err != nil {
		return err
	}
	fmt.Println("private key:", keyPath, "(never commit this)")
	fmt.Println("public  key:", hex.EncodeToString(pub))
	return nil
}

func manifest(args []string) error {
	fs := flag.NewFlagSet("manifest", flag.ContinueOnError)
	exe := fs.String("exe", "TreeClient.exe", "the launcher exe that will be downloaded")
	installer := fs.String("installer", "", "optional installer exe to advertise")
	bundle := fs.String("bundle", "", "optional zip of the assets folder, contents at the archive root")
	version := fs.String("version", "", "release version, e.g. 3.1.0")
	tag := fs.String("tag", "", "release tag, defaults to v<version>")
	notes := fs.String("notes-file", "", "markdown release notes to embed")
	minVer := fs.String("min-version", "", "oldest version allowed to install this in place")
	channel := fs.String("channel", "stable", "release channel")
	out := fs.String("out", "update.json", "manifest path to write")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *version == "" {
		return fmt.Errorf("-version is required")
	}
	if strings.HasPrefix(*version, "v") {
		*version = strings.TrimPrefix(*version, "v")
	}
	if *tag == "" {
		*tag = "v" + *version
	}

	asset, err := describe(*exe)
	if err != nil {
		return err
	}
	m := updater.Manifest{
		Version:    *version,
		Tag:        *tag,
		Published:  time.Now().UTC().Format(time.RFC3339),
		Channel:    *channel,
		MinVersion: strings.TrimPrefix(*minVer, "v"),
		Asset:      asset,
	}
	if *installer != "" {
		inst, err := describe(*installer)
		if err != nil {
			return err
		}
		m.Installer = &inst
	}
	if *bundle != "" {
		b, err := describe(*bundle)
		if err != nil {
			return err
		}
		m.Bundle = &b
	}
	if *notes != "" {
		b, err := os.ReadFile(*notes)
		if err != nil {
			return err
		}
		m.Notes = strings.TrimSpace(string(b))
	}
	body, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(*out, body, 0o644)
}

func describe(path string) (updater.Asset, error) {
	st, err := os.Stat(path)
	if err != nil {
		return updater.Asset{}, err
	}
	sum := updater.Sum(path)
	if sum == "" {
		return updater.Asset{}, fmt.Errorf("%s could not be hashed", path)
	}
	return updater.Asset{Name: filepath.Base(path), Size: st.Size(), SHA256: sum}, nil
}

func sign(args []string) error {
	fs := flag.NewFlagSet("sign", flag.ContinueOnError)
	keyFile := fs.String("key", "", "file holding the hex private seed")
	keyEnv := fs.String("key-env", "", "environment variable holding the hex private seed")
	in := fs.String("in", "update.json", "manifest to sign")
	out := fs.String("out", "update.json.sig", "signature to write")
	if err := fs.Parse(args); err != nil {
		return err
	}
	seedHex := strings.TrimSpace(keyEnvValue(*keyFile, *keyEnv))
	if seedHex == "" {
		return fmt.Errorf("no private key: pass -key FILE or -key-env NAME")
	}
	seed, err := hex.DecodeString(seedHex)
	if err != nil || len(seed) != ed25519.SeedSize {
		return fmt.Errorf("private key must be %d bytes of hex", ed25519.SeedSize)
	}
	body, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	sig := ed25519.Sign(ed25519.NewKeyFromSeed(seed), body)
	return os.WriteFile(*out, []byte(hex.EncodeToString(sig)+"\n"), 0o644)
}

func keyEnvValue(file, env string) string {
	if env != "" {
		return os.Getenv(env)
	}
	if file == "" {
		return ""
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return ""
	}
	return string(b)
}

func verify(args []string) error {
	fs := flag.NewFlagSet("verify", flag.ContinueOnError)
	pub := fs.String("pub", "", "public key hex (defaults to the key compiled into the launcher)")
	in := fs.String("in", "update.json", "manifest to check")
	sig := fs.String("sig", "update.json.sig", "signature to check")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *pub != "" {
		updater.PublicKeyHex = strings.TrimSpace(*pub)
	}
	body, err := os.ReadFile(*in)
	if err != nil {
		return err
	}
	sigBytes, err := os.ReadFile(*sig)
	if err != nil {
		return err
	}
	if err := updater.VerifySignature(body, sigBytes); err != nil {
		return err
	}
	var m updater.Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return err
	}
	fmt.Printf("ok: %s  %s  %d bytes  sha256=%s\n", m.Version, m.Asset.Name, m.Asset.Size, m.Asset.SHA256)
	return nil
}
