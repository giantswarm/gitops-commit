// Package branchfamily defines the head branches that belong to an OpenOne prefix.
package branchfamily

import "strings"

const separator = "_"

func Valid(prefix string) bool { return prefix != "" && !strings.Contains(prefix, separator) }

func Prefix(prefix string) string { return prefix + separator }

func Contains(prefix, head string) bool {
	return head == prefix || strings.HasPrefix(head, Prefix(prefix))
}
