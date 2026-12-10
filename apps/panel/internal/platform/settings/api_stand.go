package settings

import "fmt"

// APIStand holds the isolated operator stores and the origin clients use for subscriptions.
type APIStand struct {
	Settings
	Session      OperatorSession
	GitHubRepo   string
	GitHubToken  string
	PanelOrigin  string
	PublicOrigin string
	PathPrefix   string
}

func APIStandFromEnv(lookup func(string) (string, bool)) (APIStand, error) {
	base, err := UserUpdateStandFromEnv(lookup)
	if err != nil {
		return APIStand{}, err
	}
	stand := func(key string) (string, bool) { return lookup("ICESLAB_STAND_" + key) }
	origin, prefix, err := subscriptionAddress(stand)
	if err != nil {
		return APIStand{}, fmt.Errorf("stand subscription address: %w", err)
	}
	base.Snapshot, err = snapshotFromEnv(stand)
	if err != nil {
		return APIStand{}, fmt.Errorf("stand snapshot: %w", err)
	}
	if !base.Snapshot.On() {
		base.Snapshot.HWIDMaxDevices, err = hwidMaxDevices(stand)
		if err != nil {
			return APIStand{}, fmt.Errorf("stand device limit: %w", err)
		}
	}
	panelOrigin, _, err := subscriptionAddress(func(key string) (string, bool) {
		if key != "PUBLIC_URL" {
			return "", false
		}
		return stand(key)
	})
	if err != nil {
		return APIStand{}, fmt.Errorf("stand panel origin: %w", err)
	}
	repo, _ := stand("GITHUB_REPO")
	token, _ := stand("GITHUB_TOKEN")
	session, err := operatorSessionFromEnv(stand)
	if err != nil {
		return APIStand{}, err
	}
	return APIStand{PanelOrigin: panelOrigin, Session: session, Settings: base, PublicOrigin: origin, PathPrefix: prefix, GitHubRepo: repo, GitHubToken: token}, nil
}
