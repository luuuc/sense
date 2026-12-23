package swift

// commonNames is Swift's common-name set for decision 0003's second clause: a
// call to one of these on a receiver of unknown type is not emitted, because
// a match by name alone is overwhelmingly false. A SwiftUI view is a long
// chain of modifiers, each such a call.
var commonNames = map[string]bool{
	// The standard library's collections, strings and optionals.
	"append": true, "compactMap": true, "contains": true, "count": true, "decode": true,
	"description": true, "dropFirst": true, "dropLast": true, "encode": true,
	"enumerated": true, "filter": true, "first": true, "firstIndex": true, "flatMap": true,
	"forEach": true, "hasPrefix": true, "hasSuffix": true, "hash": true, "index": true,
	"insert": true, "isEmpty": true, "joined": true, "last": true, "lowercased": true,
	"map": true, "max": true, "min": true, "popLast": true, "prefix": true, "reduce": true,
	"remove": true, "removeAll": true, "removeFirst": true, "removeLast": true,
	"replacingOccurrences": true, "reversed": true, "shuffled": true, "sorted": true,
	"split": true, "suffix": true, "trimmingCharacters": true, "uppercased": true,
	"zip": true,
	// Concurrency, Combine and Foundation.
	"assign": true, "async": true, "cancel": true, "data": true, "date": true,
	"eraseToAnyPublisher": true, "format": true, "lock": true, "object": true,
	"receive": true, "removeDuplicates": true, "resume": true, "send": true, "set": true,
	"signal": true, "sink": true, "store": true, "string": true, "sync": true,
	"unlock": true, "url": true, "wait": true, "withLock": true,
	// Names too generic to place.
	"add": true, "clear": true, "close": true, "delete": true, "fetch": true, "get": true,
	"load": true, "open": true, "reset": true, "run": true, "save": true, "start": true,
	"stop": true, "update": true,
	// SwiftUI's view modifiers.
	"accessibilityHidden": true, "accessibilityIdentifier": true, "accessibilityLabel": true,
	"alert": true, "animation": true, "aspectRatio": true, "background": true, "blur": true,
	"bold": true, "border": true, "buttonStyle": true, "clipShape": true, "clipped": true,
	"contentShape": true, "contextMenu": true, "controlSize": true, "cornerRadius": true,
	"disabled": true, "environment": true, "environmentObject": true, "fill": true,
	"fixedSize": true, "focused": true, "font": true, "fontWeight": true,
	"foregroundColor": true, "foregroundStyle": true, "frame": true, "fullScreenCover": true,
	"gesture": true, "help": true, "hidden": true, "id": true, "ignoresSafeArea": true,
	"italic": true, "keyboardShortcut": true, "labelStyle": true, "layoutPriority": true,
	"lineLimit": true, "listRowBackground": true, "listRowInsets": true,
	"listRowSeparator": true, "listStyle": true, "mask": true, "matchedGeometryEffect": true,
	"multilineTextAlignment": true, "navigationBarTitleDisplayMode": true,
	"navigationDestination": true, "navigationTitle": true, "offset": true, "onAppear": true,
	"onChange": true, "onDisappear": true, "onHover": true, "onReceive": true,
	"onSubmit": true, "onTapGesture": true, "opacity": true, "overlay": true,
	"padding": true, "pickerStyle": true, "popover": true, "position": true,
	"presentationDetents": true, "refreshable": true, "resizable": true,
	"rotationEffect": true, "safeAreaInset": true, "scaleEffect": true, "scaledToFill": true,
	"scaledToFit": true, "scrollContentBackground": true, "searchable": true, "shadow": true,
	"sheet": true, "stroke": true, "submitLabel": true, "swipeActions": true,
	"symbolRenderingMode": true, "tabItem": true, "tag": true, "task": true,
	"textCase": true, "textFieldStyle": true, "tint": true, "toggleStyle": true,
	"toolbar": true, "transition": true, "zIndex": true,
}

// IsCommonName reports whether name is in Swift's common-name set. The
// resolver's Swift lane reads it, so a chain it cannot walk follows the law.
func IsCommonName(name string) bool { return commonNames[name] }

// swiftUITypes are SwiftUI's types that apps also name their own types after.
var swiftUITypes = map[string]bool{
	"Alert": true, "Alignment": true, "Anchor": true, "Angle": true, "Animation": true,
	"App": true, "Axis": true, "Binding": true, "Button": true, "Canvas": true,
	"Capsule": true, "Chart": true, "Circle": true, "Color": true, "Commands": true,
	"DatePicker": true, "Divider": true, "Edge": true, "Ellipse": true, "EmptyView": true,
	"Environment": true, "EnvironmentObject": true, "Font": true, "ForEach": true,
	"Form": true, "Gauge": true, "Gradient": true, "Grid": true, "GridRow": true,
	"Group": true, "GroupBox": true, "HStack": true, "Image": true, "Label": true,
	"Layout": true, "Link": true, "List": true, "Material": true, "Menu": true,
	"NavigationLink": true, "NavigationPath": true, "NavigationStack": true, "Path": true,
	"Picker": true, "Preview": true, "ProgressView": true, "Rectangle": true, "Scene": true,
	"ScrollView": true, "Section": true, "Shape": true, "Slider": true, "Spacer": true,
	"State": true, "StateObject": true, "Stepper": true, "Tab": true, "TabView": true,
	"Table": true, "Text": true, "TextEditor": true, "TextField": true, "Toggle": true,
	"Transaction": true, "Transition": true, "VStack": true, "View": true, "Window": true,
	"ZStack": true,
}

// IsSwiftUIType reports whether name is a SwiftUI type an app is likely to
// have a namesake of.
func IsSwiftUIType(name string) bool { return swiftUITypes[name] }
