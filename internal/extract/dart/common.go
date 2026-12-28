package dart

// commonNames is Dart's common-name set for decision 0003's second clause: a
// call to one of these on a receiver of unknown type is not emitted, because a
// match by name alone is overwhelmingly false.
var commonNames = map[string]bool{
	// The core library's collections, strings, futures and streams.
	"add": true, "addAll": true, "any": true, "asMap": true, "cast": true, "catchError": true, "clear": true,
	"compareTo": true, "complete": true, "contains": true, "containsKey": true, "elementAt": true, "endsWith": true,
	"every": true, "expand": true, "firstWhere": true, "fold": true, "forEach": true, "indexOf": true,
	"insert": true, "join": true, "lastWhere": true, "listen": true, "map": true, "padLeft": true,
	"putIfAbsent": true, "reduce": true, "remove": true, "removeAt": true, "removeWhere": true, "replaceAll": true,
	"singleWhere": true, "skip": true, "sort": true, "split": true, "startsWith": true, "sublist": true,
	"substring": true, "take": true, "then": true, "timeout": true, "toList": true, "toLowerCase": true,
	"toSet": true, "toString": true, "toUpperCase": true, "trim": true, "whenComplete": true, "where": true,
	"whereType": true,
	// Flutter.
	"build": true, "dispose": true, "initState": true, "setState": true, "notifyListeners": true, "of": true,
	"pop": true, "push": true, "copyWith": true, "createState": true, "didUpdateWidget": true,
	"addListener": true, "removeListener": true,
	// Names too generic to place.
	"call": true, "cancel": true, "close": true, "create": true, "delete": true, "encode": true, "decode": true,
	"fetch": true, "fromJson": true, "get": true, "init": true, "load": true, "open": true, "parse": true,
	"put": true, "read": true, "reset": true, "run": true, "save": true, "send": true, "set": true, "start": true,
	"stop": true, "toJson": true, "toMap": true, "update": true, "write": true,
}

// IsCommonName reports whether name is in Dart's common-name set. The resolver
// reads it, so a chain it cannot follow obeys the same rule.
func IsCommonName(name string) bool { return commonNames[name] }
