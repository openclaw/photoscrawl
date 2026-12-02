//go:build darwin

package photos

import "context"

func NewProvider() Provider {
	return FallbackProvider{
		Primary:   PhotoKitProvider{},
		Secondary: SQLiteSnapshotProvider{},
	}
}

// ConfirmAbsent asks the primary provider, the one whose enumeration Crawl
// checks; without that capability nothing is confirmed absent.
func (p FallbackProvider) ConfirmAbsent(ctx context.Context, localIdentifiers []string) ([]string, error) {
	checker, ok := p.Primary.(AbsenceChecker)
	if !ok {
		return nil, nil
	}
	return checker.ConfirmAbsent(ctx, localIdentifiers)
}
