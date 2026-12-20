package csharp

import (
	"unicode"

	sitter "github.com/tree-sitter/go-tree-sitter"

	"github.com/luuuc/sense/internal/extract"
)

// csharpCommonNames is C#'s common-name set for the receiver/confidence law's
// clause 2 (decision 0003): a call on an untyped receiver to one of these
// names is not emitted, because a match by name alone is overwhelmingly
// false. They are the BCL, LINQ, EF Core, logging, mocking and repository
// verbs every C# codebase calls constantly; most of them top grandnode2's
// count of methods called on a lowercase receiver (`GetResource` 1,640,
// `Add` 648, `Where` 478). Per-language data owned by this package.
var csharpCommonNames = map[string]bool{
	"Add": true, "AddRange": true, "All": true, "Any": true, "Append": true,
	"AppendLine": true, "AsNoTracking": true, "AsQueryable": true, "Clear": true,
	"Contains": true, "ContainsKey": true, "Count": true, "Delete": true,
	"DeleteAsync": true, "Dispose": true, "Equals": true, "Find": true,
	"First": true, "FirstOrDefault": true, "FirstOrDefaultAsync": true,
	"ForEach": true, "Format": true, "Get": true, "GetAsync": true,
	"GetById": true, "GetByIdAsync": true, "GetHashCode": true, "GetType": true,
	"GetValue": true, "GroupBy": true, "Handle": true, "Include": true,
	"IndexOf": true, "Insert": true, "InsertAsync": true, "Invoke": true,
	"IsNullOrEmpty": true, "IsNullOrWhiteSpace": true, "Join": true,
	"Last": true, "LastOrDefault": true, "LogDebug": true, "LogError": true,
	"LogInformation": true, "LogWarning": true, "Max": true, "Min": true,
	"OrderBy": true, "OrderByDescending": true, "Parse": true, "Publish": true,
	"Remove": true, "Replace": true, "Returns": true, "SaveChanges": true,
	"SaveChangesAsync": true, "Select": true, "SelectMany": true, "Send": true,
	"Setup": true, "Single": true, "SingleOrDefault": true, "Skip": true,
	"Split": true, "Sum": true, "Take": true, "ToArray": true,
	"ToDictionary": true, "ToList": true, "ToListAsync": true, "ToLower": true,
	"ToLowerInvariant": true, "ToString": true, "ToUpper": true, "Trim": true,
	"TryGetValue": true, "TryParse": true, "Update": true, "UpdateAsync": true,
	"Verify": true, "Where": true, "Write": true, "WriteLine": true,
}

// IsCommonName reports whether name is in C#'s common-name set. The resolver's
// C# lane reads it so its leaf fallback follows the same law.
func IsCommonName(name string) bool { return csharpCommonNames[name] }

// untypedReceiver reports whether a call's receiver gives no witness for its
// type: a local or parameter (`order.Save()`, by C#'s camelCase convention),
// a chain rooted in one, `this.x` for an x the class does not declare, a call
// result, or a predefined type. `this.Foo()` itself, a PascalCase root (`OrderHelper.Save()`, a
// namespace, an undeclared inherited property) and `base` keep the written
// text for the resolver's namespace lane, as before.
func untypedReceiver(expr *sitter.Node, source []byte) bool {
	if expr != nil && expr.Kind() == "this" {
		return false // this.Foo() names the enclosing class's own method
	}
	for expr != nil && expr.Kind() == "member_access_expression" {
		expr = expr.ChildByFieldName("expression")
	}
	if expr == nil {
		return false
	}
	switch expr.Kind() {
	case "base", "generic_name":
		return false
	case "identifier":
		name := extract.Text(expr, source)
		return name == "" || !unicode.IsUpper([]rune(name)[0])
	}
	return true
}
