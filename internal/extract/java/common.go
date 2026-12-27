package java

// commonNames is Java's common-name set for the receiver/confidence law's
// clause 2 (decision 0003): a call on an untyped receiver to one of these
// names is not emitted, because a match by name alone is overwhelmingly false.
// They are the Object, collection, Stream, Optional, String, builder and
// logging methods that top the count of calls on an untyped receiver in
// conductor and thingsboard, and the accessors every data class has.
// Per-language data owned by this package.
var commonNames = map[string]bool{
	"accept": true, "add": true, "addAll": true, "allMatch": true, "and": true,
	"anyMatch": true, "append": true, "apply": true, "asText": true, "body": true,
	"build": true, "clear": true, "close": true, "collect": true, "compareTo": true,
	"contains": true, "containsKey": true, "count": true, "data": true, "debug": true,
	"decode": true, "delete": true, "description": true, "distinct": true,
	"endsWith": true, "entrySet": true, "equals": true, "equalsIgnoreCase": true,
	"error": true, "execute": true, "filter": true, "find": true, "findAll": true,
	"findById": true, "findFirst": true, "flatMap": true, "forEach": true,
	"format": true, "from": true, "get": true, "getBody": true, "getBytes": true,
	"getClass": true, "getData": true, "getId": true, "getKey": true,
	"getMessage": true, "getName": true, "getSimpleName": true, "getStatus": true,
	"getString": true, "getType": true, "getValue": true, "getVersion": true,
	"hasNext": true, "hashCode": true, "id": true, "ifPresent": true,
	"indexOf": true, "info": true, "isBlank": true, "isEmpty": true,
	"isPresent": true, "iterator": true, "join": true, "key": true, "keySet": true,
	"length": true, "limit": true, "lock": true, "map": true, "mapToInt": true,
	"matches": true, "name": true, "next": true, "noneMatch": true, "of": true,
	"ofNullable": true, "orElse": true, "orElseGet": true, "orElseThrow": true,
	"parallelStream": true, "path": true, "process": true, "put": true,
	"putAll": true, "reduce": true, "remove": true, "removeIf": true,
	"replace": true, "replaceAll": true, "run": true, "save": true, "send": true,
	"set": true, "setId": true, "setName": true, "setType": true, "size": true,
	"sort": true, "sorted": true, "split": true, "startsWith": true, "status": true,
	"stream": true, "submit": true, "substring": true, "test": true, "text": true,
	"toArray": true, "toByteArray": true, "toList": true, "toLowerCase": true,
	"toMillis": true, "toString": true, "toUpperCase": true, "trace": true,
	"trim": true, "type": true, "unlock": true, "update": true, "url": true,
	"value": true, "valueOf": true, "values": true, "warn": true, "with": true,
}

// IsCommonName reports whether a method name is too common to guess by.
func IsCommonName(name string) bool { return commonNames[name] }
