package download

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"academic-search/internal/apperr"
)

// recordID is the deterministic download identity for a work/candidate/path triple.
func recordID(workID, candidateURL, finalPath string) string {
	sum := sha256.Sum256([]byte(workID + "\x00" + candidateURL + "\x00" + finalPath))
	return hex.EncodeToString(sum[:])
}

// resolvePaths sanitizes filename and builds final/temp paths constrained to root.
func resolvePaths(root, filename string) (finalPath, tempPath, safeName string, err error) {
	safeName, err = SafeFilename(filename)
	if err != nil {
		return "", "", "", err
	}
	cleanRoot, err := filepath.Abs(filepath.Clean(root))
	if err != nil {
		return "", "", "", apperr.Wrap(apperr.CodeInvalidArgument, "resolve download root", err)
	}
	finalPath = filepath.Join(cleanRoot, safeName)
	finalPath, err = filepath.Abs(finalPath)
	if err != nil {
		return "", "", "", apperr.Wrap(apperr.CodeInvalidArgument, "resolve final path", err)
	}
	if !pathWithinRoot(cleanRoot, finalPath) {
		return "", "", "", apperr.New(apperr.CodeInvalidArgument, "final path escapes download root")
	}
	tempPath = finalPath + ".tmp"
	if !pathWithinRoot(cleanRoot, tempPath) {
		return "", "", "", apperr.New(apperr.CodeInvalidArgument, "temporary path escapes download root")
	}
	return finalPath, tempPath, safeName, nil
}

func pathWithinRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) {
		return false
	}
	return true
}

// partialPath isolates resumable bytes by work, source URL and destination.
// A second paper or version using the same filename must never reuse them.
func partialPath(root, id string) string {
	return filepath.Join(root, "academic-"+id+".pdf.tmp")
}

func checkRegularFile(path string) error {
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return apperr.Wrap(apperr.CodeStorage, "inspect download path", err)
	}
	if !info.Mode().IsRegular() {
		return apperr.New(apperr.CodePolicyDenied, "download path must be a regular file")
	}
	return nil
}

// conflictPath returns a deterministic alternate final path using the first 8 hex of sha.
func conflictPath(finalPath, shaHex string) string {
	ext := filepath.Ext(finalPath)
	stem := strings.TrimSuffix(finalPath, ext)
	if len(shaHex) > 8 {
		shaHex = shaHex[:8]
	}
	return fmt.Sprintf("%s-%s%s", stem, shaHex, ext)
}

func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func fileSize(path string) (int64, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}
