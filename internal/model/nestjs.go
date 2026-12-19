package model

// NestEnhancerDecorators are the NestJS decorators that apply a class to the
// decorated controller, resolver or handler without the decorated code ever
// calling it: Nest runs the guard, interceptor, filter or pipe itself. The
// TypeScript extractor turns each class argument into a calls edge from the
// decorated symbol.
var NestEnhancerDecorators = map[string]bool{
	"UseGuards":       true,
	"UseInterceptors": true,
	"UseFilters":      true,
	"UsePipes":        true,
}

// NestProviderSwapKeys are the provider-object keys whose value names the
// class Nest hands out for a token: `{ provide: T, useClass: C }` and
// `{ provide: T, useExisting: C }`. `useFactory` and `useValue` name no
// class, so they are deliberately absent.
var NestProviderSwapKeys = map[string]bool{
	"useClass":    true,
	"useExisting": true,
}
