package model

import "strings"

// CompareWalk orders two paths the way a scan walks the tree: a folder's content
// comes before the file next to it that starts with the folder's name
// (foo/bar.rb, then foo.rb).
func CompareWalk(a, b string) int {
	return strings.Compare(strings.ReplaceAll(a, "/", "\x01"), strings.ReplaceAll(b, "/", "\x01"))
}
