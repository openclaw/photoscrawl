//go:build darwin && cgo

package archive

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestManifestRejectsFirmlinkedSyncDestination(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	directory := filepath.Join(root, "Documents")
	if err := os.Mkdir(directory, 0700); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(directory)
	if err != nil {
		t.Fatal(err)
	}
	alias := "/System/Volumes/Data" + resolved
	info, err := os.Stat(alias)
	if err != nil {
		t.Skip("synthetic directory has no system data-volume alias")
	}
	original, err := os.Stat(directory)
	if err != nil || !os.SameFile(original, info) {
		t.Skip("system data-volume path is not a firmlink alias")
	}
	if err := verifyManifestDestination(filepath.Join(alias, "manifest.json")); err == nil {
		t.Fatal("accepted a firmlink alias of Documents")
	}
}

func TestPrivateManifestRemovesMacACL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "manifest.json")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if out, err := exec.Command("/bin/chmod", "+a", "everyone allow read", path).CombinedOutput(); err != nil {
		t.Fatalf("install synthetic ACL: %v %s", err, out)
	}
	if err := verifyPrivateFile(file); err == nil {
		t.Fatal("accepted an extended read ACL")
	}
	if err := protectPrivateFile(file); err != nil {
		t.Fatal(err)
	}
	if err := verifyPrivateFile(file); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("/bin/ls", "-le", path).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "everyone") {
		t.Fatal("retained ACL")
	}
}
func TestLocalResourceGuardRestoresThreadPolicy(t *testing.T) {
	for i := 0; i < 2; i++ {
		restore, err := localResourceGuard()
		if err != nil {
			t.Fatal(err)
		}
		if err := restore(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPrivateManifestStagesBeforePublishing(t *testing.T) {
	parent := t.TempDir()
	destination := filepath.Join(parent, "final.json")
	if out, err := exec.Command("/bin/chmod", "+a", "everyone allow read,execute,file_inherit,directory_inherit", parent).CombinedOutput(); err != nil {
		t.Fatalf("inheritance setup: %v %s", err, out)
	}
	if _, _, _, err := createPrivateManifest(destination); err == nil {
		t.Fatal("accepted parent with inherited ACL")
	}
	if out, err := exec.Command("/bin/chmod", "-N", parent).CombinedOutput(); err != nil {
		t.Fatalf("remove synthetic parent ACL: %v %s", err, out)
	}
	if err := os.Chmod(parent, 0700); err != nil {
		t.Fatal(err)
	}
	file, publish, cleanup, err := createPrivateManifest(destination)
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if _, err := os.Stat(destination); !os.IsNotExist(err) {
		t.Fatal("exposed final path before protection")
	}
	out, err := exec.Command("/bin/ls", "-le", file.Name()).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "everyone") {
		t.Fatal("staged file inherited ACL")
	}
	if _, err := file.WriteString("synthetic-private-content"); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := publish(); err != nil {
		t.Fatal(err)
	}
	out, err = exec.Command("/bin/ls", "-le", destination).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "everyone") {
		t.Fatal("published inode inherited ACL")
	}
	if err := publish(); err == nil {
		t.Fatal("replaced existing output")
	}
}

func TestManifestRejectsAncestorMutationACL(t *testing.T) {
	for _, rule := range []string{"everyone allow delete_child", "everyone deny delete"} {
		t.Run(rule, func(t *testing.T) {
			root := t.TempDir()
			if err := os.Chmod(root, 0700); err != nil {
				t.Fatal(err)
			}
			if output, err := exec.Command("/bin/chmod", "+a", rule, root).CombinedOutput(); err != nil {
				t.Fatalf("ACL: %s %v", output, err)
			}
			t.Cleanup(func() { _ = exec.Command("/bin/chmod", "-N", root).Run() })
			err := verifyManifestAncestors(root)
			if strings.Contains(rule, "allow") && err == nil {
				t.Fatal("accepted mutation ACL")
			}
			if strings.Contains(rule, "deny") && err != nil {
				t.Fatalf("rejected safe deny ACL: %v", err)
			}
		})
	}
}
