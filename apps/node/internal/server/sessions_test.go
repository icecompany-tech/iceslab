package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/icecompany-tech/iceslab/apps/node/internal/core"
	"github.com/icecompany-tech/iceslab/apps/node/internal/dto"
)

type unavailableSessionCore struct{ fakeAdapter }

func (*unavailableSessionCore) LiveSessions(context.Context) (dto.LiveSessions, error) {
	return dto.LiveSessions{}, errors.New("offline")
}
func (*unavailableSessionCore) RestartSessions(context.Context, dto.RestartSessions) (bool, error) {
	return false, nil
}

type streamObservationCore struct{ fakeAdapter }

func (*streamObservationCore) LiveStreams(context.Context) ([]dto.LiveStream, bool, error) {
	return []dto.LiveStream{{UserID: "fixture", Bytes: 128}}, true, nil
}
func TestSessionsKeepHealthySourceOnAMixedNode(t *testing.T) {
	server := Server{cfg: Config{Adapters: []core.CoreAdapter{&unavailableSessionCore{}, &streamObservationCore{}}}}
	recorder := httptest.NewRecorder()
	server.handleSessions(recorder, httptest.NewRequest("GET", "/sessions", nil))
	var reply dto.LiveSessions
	if err := json.Unmarshal(recorder.Body.Bytes(), &reply); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != 200 || reply.Complete || reply.Ticket != "" || len(reply.Streams) != 1 || len(reply.Sources) != 1 || reply.Sources[0] != "hysteria" {
		t.Fatal("an unavailable core hid the other source, invented a restart or concealed the missing coverage")
	}
}
