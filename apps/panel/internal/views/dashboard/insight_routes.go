package dashboard

import (
	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/views/dashboard/insights"
)

func RegisterInsights(api, session huma.API, overview *Overview) {
	insights.Register(api, session, insights.New(overview.db, overview.clock))
}
