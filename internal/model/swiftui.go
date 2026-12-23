package model

// SwiftUI hands a view its dependencies through the environment. An
// ancestor puts a value in, a descendant reads it back by its type or by a
// key, and no call connects the two.

// SwiftUIEnvironment is the property wrapper that reads the environment:
// `@Environment(Theme.self)` by type, `@Environment(\.printer)` by key.
const SwiftUIEnvironment = "Environment"

// SwiftUIEnvironmentValues is the type every environment key is a property
// of: `\.printer` is EnvironmentValues.printer.
const SwiftUIEnvironmentValues = "EnvironmentValues"

// SwiftUIEntry is the macro that declares a key as a stored-looking property
// of EnvironmentValues. The property it makes is computed.
const SwiftUIEntry = "Entry"

// SwiftUIInjectors are the view modifiers that put a value in the
// environment: `.environmentObject(session)`, `.environment(theme)`,
// `.environment(\.printer, office)`.
var SwiftUIInjectors = map[string]bool{"environment": true, "environmentObject": true}

// SwiftUIViewBody is the property every view declares. View itself is Apple's
// and never indexed, so this is what tells a view from the other types.
const SwiftUIViewBody = "body"
