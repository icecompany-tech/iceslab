package kernel

import "context"

type monitoringOverviewKey struct{}

// WithMonitoringOverview limits the dashboard to its public monitoring aggregates.
func WithMonitoringOverview(ctx context.Context) context.Context {
	return context.WithValue(ctx, monitoringOverviewKey{}, true)
}

func MonitoringOverview(ctx context.Context) bool {
	return ctx.Value(monitoringOverviewKey{}) == true
}
