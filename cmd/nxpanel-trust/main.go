package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/luoye663/nxpanel/internal/nginxmodule"
	"github.com/luoye663/nxpanel/internal/trust"
	"github.com/luoye663/nxpanel/internal/update"
)

func main() {
	input := flag.String("sign", "", "path to reviewed trust policy JSON to sign offline")
	check := flag.String("check", "", "directory containing a signed trust policy to verify")
	output := flag.String("out", "", "new directory for the signed trust policy")
	key := flag.String("key", "", "path to the signing seed file (key-id:BASE64)")
	previous := flag.String("previous", "", "directory containing the previous signed trust policy")

	signCatalog := flag.Bool("sign-catalog", false, "sign a module catalog draft (reads stdin or -in, or signs -seq + -sha256 offline) and prints key-id:BASE64 to stdout")
	inFile := flag.String("in", "", "path to catalog draft JSON (defaults to stdin for -sign-catalog)")
	seq := flag.Uint64("seq", 0, "catalog sequence for offline digest signing")
	digest := flag.String("sha256", "", "catalog JSON SHA-256 hex digest for offline digest signing")
	testDomain := flag.Bool("test", false, "sign using the test catalog domain (module_dev only)")
	flag.Parse()

	if *signCatalog {
		if *key == "" || *input != "" || *check != "" || *output != "" {
			log.Fatal("use -sign-catalog -key FILE [-in FILE | -seq N -sha256 HEX]")
		}
		sig, summary, err := runSignCatalog(*key, *inFile, os.Stdin, *seq, *digest, *testDomain)
		if err != nil {
			log.Fatal(err)
		}
		if summary != "" {
			_, _ = fmt.Fprint(os.Stderr, summary)
		}
		_, _ = fmt.Fprintln(os.Stdout, sig)
		return
	}

	root, now := os.Getenv("NXPANEL_ROOT_PUBLIC_KEY"), time.Now()
	var signed trust.Signed
	var err error
	switch {
	case *input != "" && *check == "" && *output != "" && *key != "":
		signed, err = signTrustPolicy(*input, *key, root, now)
	case *check != "" && *input == "" && *output == "" && *key == "":
		signed, err = trust.ReadDir(*check)
	default:
		log.Fatal("use -sign FILE -key FILE -out NEW_DIR, -check DIR, or -sign-catalog -key FILE")
	}
	if err != nil {
		log.Fatal(err)
	}
	policy, next, err := signed.Verify(root, trust.Floor{}, now)
	if err == nil {
		err = policy.RequireCurrent(now)
	}
	if err == nil && *previous != "" {
		previousRoot := os.Getenv("NXPANEL_PREVIOUS_ROOT_PUBLIC_KEY")
		if previousRoot == "" {
			previousRoot = root
		}
		err = checkSequence(*previous, previousRoot, now, next.Sequence)
	}
	if err != nil {
		log.Fatal(err)
	}
	if *input != "" {
		if err := writePolicy(*output, signed); err != nil {
			log.Fatal(err)
		}
	}
}

func runSignCatalog(keyPath, inPath string, stdin io.Reader, seq uint64, digest string, testDomain bool) (string, string, error) {
	seedRaw, err := trust.ReadFile(keyPath, trust.MaxSig)
	if err != nil {
		return "", "", err
	}
	keyID, private, err := trust.PrivateKey(string(seedRaw))
	if err != nil {
		return "", "", err
	}
	if seq != 0 || digest != "" {
		if inPath != "" {
			return "", "", errors.New("cannot combine -in with -seq/-sha256")
		}
		sig, err := nginxmodule.SignCatalogDigest(seq, strings.ToLower(strings.TrimSpace(digest)), keyID, private, testDomain)
		if err != nil {
			return "", "", err
		}
		summary := fmt.Sprintf("Signed catalog digest (offline): seq=%d sha256=%s key=%s\n", seq, strings.ToLower(strings.TrimSpace(digest)), keyID)
		return sig, summary, nil
	}

	var raw []byte
	if inPath != "" {
		raw, err = trust.ReadFile(inPath, nginxmodule.MaxCatalog)
	} else {
		raw, err = io.ReadAll(io.LimitReader(stdin, nginxmodule.MaxCatalog+1))
		if err == nil && len(raw) > nginxmodule.MaxCatalog {
			err = errors.New("catalog draft exceeds size limit")
		}
	}
	if err != nil {
		return "", "", err
	}
	var catalog nginxmodule.Catalog
	if err := update.Decode(bytes.NewReader(raw), &catalog); err != nil {
		return "", "", fmt.Errorf("invalid catalog draft JSON: %w", err)
	}
	if err := catalog.Validate(testDomain); err != nil {
		return "", "", err
	}
	sig, err := nginxmodule.SignCatalog(raw, keyID, private, testDomain)
	if err != nil {
		return "", "", err
	}
	return sig, formatCatalogSummary(catalog, fmt.Sprintf("%x", sha256.Sum256(raw)), keyID), nil
}

func formatCatalogSummary(catalog nginxmodule.Catalog, digest, keyID string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "=== 待签模块目录核对 ===\n")
	fmt.Fprintf(&b, "序号: %d | 有效期: %s ~ %s\n", catalog.Sequence, catalog.IssuedAt.UTC().Format(time.RFC3339), catalog.ExpiresAt.UTC().Format(time.RFC3339))
	fmt.Fprintf(&b, "摘要: %s | 签名密钥: %s\n", digest, keyID)
	fmt.Fprintf(&b, "模块数量: %d\n", len(catalog.Modules))
	for _, m := range catalog.Modules {
		fmt.Fprintf(&b, "  - %s (%s) symbol=%s", m.ID, m.Name, m.Symbol)
		if m.Repository != "" {
			fmt.Fprintf(&b, " repo=%s", m.Repository)
		}
		b.WriteByte('\n')
		if m.RuntimeDeps != nil {
			osKeys := make([]string, 0, len(m.RuntimeDeps.Packages))
			for k := range m.RuntimeDeps.Packages {
				osKeys = append(osKeys, k)
			}
			sort.Strings(osKeys)
			parts := make([]string, 0, len(osKeys))
			for _, k := range osKeys {
				parts = append(parts, k+"="+strings.Join(m.RuntimeDeps.Packages[k], ","))
			}
			fmt.Fprintf(&b, "      依赖: %s (%s)\n", m.RuntimeDeps.SharedLib, strings.Join(parts, "; "))
		}
		for _, r := range m.Releases {
			if r.Source != nil {
				fmt.Fprintf(&b, "      版本 %s: source=%s (%d B)\n", r.Tag, r.Source.SHA256[:16]+"...", r.Source.Size)
			} else {
				fmt.Fprintf(&b, "      版本 %s: test assets=%d\n", r.Tag, len(r.Assets))
			}
		}
	}
	fmt.Fprintf(&b, "========================\n")
	return b.String()
}

func signTrustPolicy(input, key, root string, now time.Time) (trust.Signed, error) {
	raw, err := trust.ReadFile(input, trust.MaxPolicy)
	if err != nil {
		return trust.Signed{}, err
	}
	seed, err := trust.ReadFile(key, trust.MaxSig)
	if err != nil {
		return trust.Signed{}, err
	}
	_, private, err := trust.AuthorizedPrivate(string(seed), root)
	if err != nil {
		return trust.Signed{}, err
	}
	raw, err = trust.WithDefaultValidity(raw, now)
	if err != nil {
		return trust.Signed{}, err
	}
	return trust.Sign(raw, private)
}

func checkSequence(dir, root string, now time.Time, sequence uint64) error {
	signed, err := trust.ReadDir(dir)
	if err != nil {
		return err
	}
	_, previous, err := signed.Verify(root, trust.Floor{}, now)
	if err != nil {
		return err
	}
	if sequence <= previous.Sequence {
		return errors.New("new trust policy must increase the sequence")
	}
	return nil
}

func writePolicy(dir string, signed trust.Signed) error {
	if err := os.Mkdir(dir, 0755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, trust.Name), signed.Policy, 0644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, trust.Signature), signed.Signature, 0644)
}
