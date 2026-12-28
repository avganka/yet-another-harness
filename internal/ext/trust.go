package ext

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/alexkalmuk/ai-harness/internal/core"
)

func (c Connector) NeedsTrust() bool {
	return c.Project && (len(c.commands()) != 0 || len(c.secretKeys()) != 0 || c.grantsWrite())
}

func resolveCommand(root, executable string) (string, error) {
	if filepath.IsAbs(executable) {
		return filepath.EvalSymlinks(executable)
	}
	if filepath.Base(executable) != executable {
		return filepath.EvalSymlinks(filepath.Join(root, executable))
	}
	p, err := exec.LookPath(executable)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(p)
}

type verifiedFile struct {
	path string
	info os.FileInfo
}

type trustedRun struct {
	executables map[string]string
	files       []verifiedFile
}

func (t *trustedRun) verify() error {
	if t == nil {
		return nil
	}
	for _, vf := range t.files {
		st, err := os.Lstat(vf.path)
		if err != nil || !st.Mode().IsRegular() || !os.SameFile(vf.info, st) || vf.info.Size() != st.Size() || !vf.info.ModTime().Equal(st.ModTime()) {
			return errors.New("FORBIDDEN: connector executable or trusted file changed after trust check")
		}
	}
	return nil
}

func executableDigest(path string) (string, os.FileInfo, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", nil, err
	}
	f, err := os.OpenFile(resolved, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return "", nil, errors.New("trust input must be a regular file")
	}
	hash := sha256.New()
	if _, err := io.Copy(hash, f); err != nil {
		return "", nil, err
	}
	return hex.EncodeToString(hash.Sum(nil)), st, nil
}

func (c Connector) fingerprint(root string) (string, error) {
	digest, _, err := c.fingerprintWithFiles(root)
	return digest, err
}

func (c Connector) fingerprintWithFiles(root string) (string, *trustedRun, error) {
	hash := sha256.New()
	encoder := json.NewEncoder(hash)
	_ = encoder.Encode(c.ConnectorConfig)
	run := &trustedRun{executables: make(map[string]string)}
	digestFile := func(p string) (string, error) {
		resolved, err := filepath.EvalSymlinks(p)
		if err != nil {
			return "", err
		}
		digest, st, err := executableDigest(resolved)
		if err != nil {
			return "", err
		}
		run.files = append(run.files, verifiedFile{path: resolved, info: st})
		_ = encoder.Encode(digest)
		return resolved, nil
	}
	for _, command := range c.commands() {
		p, err := resolveCommand(root, command[0])
		if err != nil {
			return "", nil, err
		}
		resolved, err := digestFile(p)
		if err != nil {
			return "", nil, err
		}
		run.executables[command[0]] = resolved
		// Include interpreter script arguments and other regular files passed directly.
		for _, arg := range command[1:] {
			p := arg
			if !filepath.IsAbs(p) {
				p = filepath.Join(root, p)
			}
			if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
				if _, err := digestFile(p); err != nil {
					return "", nil, err
				}
			}
		}
	}
	for _, file := range c.TrustFiles {
		if !filepath.IsAbs(file) {
			file = filepath.Join(root, file)
		}
		if _, err := digestFile(file); err != nil {
			return "", nil, err
		}
	}
	return hex.EncodeToString(hash.Sum(nil)), run, nil
}

func readTrust(home string) (map[string]map[string]string, error) {
	entries := make(map[string]map[string]string)
	f, err := readPrivate(filepath.Join(home, "trusted.json"))
	if os.IsNotExist(err) {
		return entries, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if err := json.NewDecoder(f).Decode(&entries); err != nil || entries == nil {
		return nil, errors.New("invalid trusted.json")
	}
	return entries, nil
}

func (s *Service) Trust(names []string, approve func(map[string]string) error) error {
	digests := make(map[string]string)
	for _, name := range names {
		c, ok := s.Connectors[name]
		if !ok || !c.NeedsTrust() {
			return fmt.Errorf("connector %q does not require project trust", name)
		}
		digest, err := c.fingerprint(s.Root)
		if err != nil {
			return err
		}
		digests[name] = digest
	}
	if len(digests) == 0 {
		return errors.New("no project connectors require trust")
	}
	if err := approve(digests); err != nil {
		return err
	}
	return withStoreLock(s.Home, "trust", func() error {
		entries, err := readTrust(s.Home)
		if err != nil {
			return err
		}
		if entries[s.CommonDir] == nil {
			entries[s.CommonDir] = make(map[string]string)
		}
		for name, digest := range digests {
			entries[s.CommonDir][name] = digest
		}
		encoded, err := json.MarshalIndent(entries, "", "  ")
		if err != nil {
			return err
		}
		return core.WriteFileAtomic(filepath.Join(s.Home, "trusted.json"), encoded, 0600)
	})
}

func (s *Service) checkTrust(c Connector) (*trustedRun, error) {
	if !c.NeedsTrust() {
		return nil, nil
	}
	entries, err := readTrust(s.Home)
	if err != nil {
		return nil, err
	}
	expected := entries[s.CommonDir][c.Name]
	if expected != "" {
		digest, run, err := c.fingerprintWithFiles(s.Root)
		if err == nil && expected == digest {
			return run, nil
		}
	}
	return nil, fmt.Errorf("FORBIDDEN: project connector %q needs fresh trust from the user (agent-flow ext trust %s)", c.Name, c.Name)
}
