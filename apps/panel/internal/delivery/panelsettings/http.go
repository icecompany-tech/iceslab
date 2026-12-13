// Package panelsettings serves the operator's subscription delivery settings.
package panelsettings

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/delivery/subpage"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/platform/appsettings"
	"github.com/icecompany-tech/iceslab/apps/panel/internal/subscribers/contract"
)

func editableKeys() []string {
	return strings.Fields("brandName subscriptionProfileTitle subscriptionUpdateIntervalHours subscriptionSupportUrl subscriptionAnnounceTemplate subscriptionRoutingPreset subscriptionEntryPoolSize subscriptionTlsFragment subscriptionCustomRoutingRules subscriptionCustomDomainLists defaultLocale subscriptionPageLocale subscriptionPageApps subscriptionDefaultFormat subscriptionLinkShape subscriptionDeadTexts subscriptionPublicHost")
}

type operatorSettings struct{ Body map[string]any }

func RegisterRead(api huma.API, store *appsettings.Settings, subscribers *contract.People, prefix string) {
	huma.Register(api, huma.Operation{OperationID: "getOperatorSettings", Method: http.MethodGet, Path: "/api/settings", Summary: "Read operator settings"}, func(ctx context.Context, _ *struct{}) (*operatorSettings, error) {
		rows, err := store.AllValues(ctx)
		if err != nil {
			return nil, fmt.Errorf("read operator settings: %w", err)
		}
		count, err := subscribers.ActiveSubscriptions(ctx)
		if err != nil {
			return nil, fmt.Errorf("read active subscriptions: %w", err)
		}
		values := make(map[string]any, len(rows)+4)
		for _, key := range editableKeys() {
			values[key] = nil
		}
		for key, raw := range rows {
			values[key] = json.RawMessage(raw)
		}
		values["subscriptionPageAppOptions"] = subpage.AppOptions()
		values["subscriptionPathPrefix"] = prefix
		values["subscriptionPathPrefixSource"] = "env"
		values["subscriptionActiveCount"] = count
		return &operatorSettings{Body: values}, nil
	})
}
