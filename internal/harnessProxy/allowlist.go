package harnessProxy

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"

	"github.com/mattthew/optine/internal/harnessPermissions"
	"github.com/mattthew/optine/internal/harnessSnapshotter"
)

// domainList is one workspace's saved network decisions. It lives in
// <config dir>/network, outside the workspace and never mounted into the
// sandbox, and the permission policies refuse agent writes to it in both
// modes. The user may edit it by hand: Deny entries beat Allow entries.
//
// An entry is "host:port" (what "always" saves), "host" (any port), or a
// wildcard the user writes themselves: "*.example.com" or
// "*.example.com:443", which match subdomains only.
type domainList struct {
	Workspace string   `json:"workspace"`
	Allow     []string `json:"allow"`
	Deny      []string `json:"deny"`
}

// ListPath is the workspace's allow and deny list file, or "" without a
// config dir.
func ListPath(workspace string) string {
	dir := harnessPermissions.ConfigSubdir(harnessPermissions.NetworkDirName)
	if dir == "" || workspace == "" {
		return ""
	}

	sum := sha256.Sum256([]byte(workspace))

	return filepath.Join(dir, hex.EncodeToString(sum[:8])+".json")
}

// loadList reads the workspace's list; a missing file is an empty list. A
// file that cannot be read or parsed is an error, and the caller denies.
func loadList(workspace string) (domainList, error) {
	list := domainList{Workspace: workspace}

	path := ListPath(workspace)
	if path == "" {
		return list, nil
	}

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return list, nil
	}
	if err != nil {
		return list, err
	}

	if err := json.Unmarshal(data, &list); err != nil {
		return list, err
	}

	return list, nil
}

// saveAllow adds hostport to the workspace's allow entries.
func saveAllow(workspace, hostport string) error {
	path := ListPath(workspace)
	if path == "" {
		return errors.New("optine config dir unavailable, cannot save the allowlist")
	}

	list, err := loadList(workspace)
	if err != nil {
		return err
	}

	for _, e := range list.Allow {
		if e == hostport {
			return nil
		}
	}
	list.Workspace = workspace
	list.Allow = append(list.Allow, hostport)

	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}

	return harnessSnapshotter.WriteAtomic(path, append(data, '\n'), 0o600)
}

// matches reports whether any entry covers host and port.
func matches(entries []string, host, port string) bool {
	for _, e := range entries {
		e = strings.ToLower(strings.TrimSpace(e))

		eHost, ePort := e, ""
		if h, p, err := net.SplitHostPort(e); err == nil {
			eHost, ePort = h, p
		}
		if ePort != "" && ePort != port {
			continue
		}

		if suffix, ok := strings.CutPrefix(eHost, "*."); ok {
			if strings.HasSuffix(host, "."+suffix) {
				return true
			}
			continue
		}

		if eHost == host {
			return true
		}
	}

	return false
}
