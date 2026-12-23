package model

// SwiftKnownProtocols are the protocols and raw types from outside the repo
// whose reach is known: conforming hands the framework the members and
// associated types listed and nothing else, and nothing looks a conforming type up by itself. A type that
// states any other base may be found, or have its members called, by code no
// index sees.
var SwiftKnownProtocols = map[string][]string{
	// SwiftUI.
	"View": {SwiftUIViewBody, "Body"}, "ViewModifier": {SwiftUIViewBody, "Body"}, "Scene": {SwiftUIViewBody},
	"Commands": {SwiftUIViewBody}, "ToolbarContent": {SwiftUIViewBody}, "CustomizableToolbarContent": {SwiftUIViewBody},
	"ButtonStyle": {"makeBody"}, "PrimitiveButtonStyle": {"makeBody"}, "LabelStyle": {"makeBody"},
	"ToggleStyle": {"makeBody"}, "ProgressViewStyle": {"makeBody"}, "GroupBoxStyle": {"makeBody"},
	"Shape":            {"path", "sizeThatFits", "animatableData", "AnimatableData", "role", "layoutDirectionBehavior"},
	"InsettableShape":  {"path", "inset", "InsetShape", "sizeThatFits", "animatableData", "role", "layoutDirectionBehavior"},
	"PreferenceKey":    {"defaultValue", "reduce", "Value"},
	"EnvironmentKey":   {"defaultValue"},
	"ObservableObject": {"objectWillChange", "ObjectWillChangePublisher"},
	// The standard library and Foundation.
	"Equatable": nil, "Comparable": nil, "Sendable": nil, "Error": nil, "AnyObject": nil,
	"Hashable": {"hash", "hashValue"}, "Identifiable": {"id", "ID"}, "CaseIterable": {"allCases", "AllCases"},
	"RawRepresentable": {"rawValue", "RawValue"},
	"Codable":          {"encode", "CodingKeys"}, "Encodable": {"encode", "CodingKeys"}, "Decodable": {"CodingKeys"},
	"CodingKey":                    {"stringValue", "intValue"},
	"CustomStringConvertible":      {"description"},
	"CustomDebugStringConvertible": {"debugDescription"},
	"LocalizedError":               {"errorDescription", "failureReason", "recoverySuggestion", "helpAnchor"},
	// The raw types of an enum.
	"String": nil, "Character": nil, "Double": nil, "Float": nil, "CGFloat": nil,
	"Int": nil, "Int8": nil, "Int16": nil, "Int32": nil, "Int64": nil,
	"UInt": nil, "UInt8": nil, "UInt16": nil, "UInt32": nil, "UInt64": nil,
}
