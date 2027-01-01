// Package tagref defines the shared snapshot tag format for Silt and siltpmd.
package tagref

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"
)

type Tag struct {
	Name     string `json:"name"`
	Snapshot string `json:"snapshot"`
	Message  string `json:"message,omitempty"`
}

var snapshotID = regexp.MustCompile("^([0-9a-f]{64}|s[0-9a-f]{11})$")
var namePattern = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.+/-]*$")

func IsSnapshot(id string) bool { return snapshotID.MatchString(id) }
func ValidateName(name string) error {
	if len(name) > 200 || !namePattern.MatchString(name) || IsSnapshot(name) || strings.EqualFold(name, "HEAD") || strings.Contains(name, "..") {
		return fmt.Errorf("invalid tag name %q", name)
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || strings.HasPrefix(part, ".") || strings.HasSuffix(part, ".") || strings.HasSuffix(part, ".lock") {
			return fmt.Errorf("invalid tag name %q", name)
		}
	}
	return nil
}
func (t Tag) Validate() error {
	if err := ValidateName(t.Name); err != nil {
		return err
	}
	if !IsSnapshot(t.Snapshot) || len(t.Message) > 8192 || !utf8.ValidString(t.Message) || strings.ContainsRune(t.Message, 0) {
		return fmt.Errorf("invalid tag data for %q", t.Name)
	}
	return nil
}
