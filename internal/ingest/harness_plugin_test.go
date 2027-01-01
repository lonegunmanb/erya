package ingest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"

	sdk "github.com/lonegunmanb/sofa/nib/sdk/go"
	harnessv2 "github.com/lonegunmanb/sofa/nib/sdk/go/harnessv2"
)

const (
	ingestConformanceChildProbeEnv = "INGEST_CONFORMANCE_CHILD_PROBE"
	ingestConformanceChildOutEnv   = "INGEST_CONFORMANCE_CHILD_OUT"
	ingestConformanceTrustedInEnv  = "INGEST_CONFORMANCE_TRUSTED_INPUT"
)

func TestMain(m *testing.M) {
	if os.Getenv("NIB_HARNESS_PLUGIN") == "nib-harness-v2" {
		sdk.Serve(&ingestTestHarnessServer{})
		return
	}
	os.Exit(m.Run())
}

type ingestTestHarnessServer struct {
	harnessv2.UnimplementedAgentHarnessServer
}

func (s *ingestTestHarnessServer) GetCapabilities(
	context.Context,
	*harnessv2.GetCapabilitiesRequest,
) (*harnessv2.GetCapabilitiesResponse, error) {
	return &harnessv2.GetCapabilitiesResponse{
		HarnessName:     "erya-ingest-test",
		ProtocolVersion: 2,
		BuiltinTools: []*harnessv2.BuiltinToolSpec{{
			Name:     "read",
			Category: harnessv2.ToolCategory_TOOL_CATEGORY_READ,
		}},
	}, nil
}

func (s *ingestTestHarnessServer) OpenSession(
	_ context.Context,
	req *harnessv2.OpenSessionRequest,
) (*harnessv2.OpenSessionResponse, error) {
	if os.Getenv(ingestConformanceChildProbeEnv) != "1" &&
		(req.GetModel() != "configured-model" ||
			req.GetProfile() != "configured-profile" ||
			req.GetPermissionMode() != "configured-safe") {
		return nil, fmt.Errorf(
			"unexpected harness settings: model=%q profile=%q permission_mode=%q",
			req.GetModel(),
			req.GetProfile(),
			req.GetPermissionMode(),
		)
	}
	return &harnessv2.OpenSessionResponse{SessionId: req.GetSessionId()}, nil
}

func (s *ingestTestHarnessServer) RunTurn(stream harnessv2.AgentHarness_RunTurnServer) error {
	frame, err := stream.Recv()
	if err != nil {
		return err
	}
	start := frame.GetStartTurn()
	if start == nil {
		return fmt.Errorf("expected start_turn, got %T", frame.GetPayload())
	}
	if os.Getenv(ingestConformanceChildProbeEnv) == "1" {
		return runConformanceHarnessProbe()
	}
	raw, err := json.Marshal(executorBaseIR(false))
	if err != nil {
		return err
	}
	if err := stream.Send(&harnessv2.PluginTurnFrame{
		Payload: &harnessv2.PluginTurnFrame_Event{
			Event: &harnessv2.SessionEvent{
				EventId: "evt-ingest-test",
				Kind:    harnessv2.SessionEventKind_SESSION_EVENT_KIND_MODEL_STEP_STARTED,
			},
		},
	}); err != nil {
		return err
	}
	return stream.Send(&harnessv2.PluginTurnFrame{
		Payload: &harnessv2.PluginTurnFrame_TurnResult{
			TurnResult: &harnessv2.TurnResult{
				TurnId:       start.GetTurnId(),
				FinalContent: string(raw),
			},
		},
	})
}

func (s *ingestTestHarnessServer) CloseSession(
	context.Context,
	*harnessv2.CloseSessionRequest,
) (*harnessv2.CloseSessionResponse, error) {
	return &harnessv2.CloseSessionResponse{}, nil
}

func runConformanceHarnessProbe() error {
	outPath := strings.TrimSpace(os.Getenv(ingestConformanceChildOutEnv))
	if outPath == "" {
		return fmt.Errorf("conformance harness probe missing environment report path")
	}
	rawEnv, err := json.Marshal(os.Environ())
	if err != nil {
		return fmt.Errorf("conformance harness probe marshal environment: %w", err)
	}
	if err := os.WriteFile(outPath, rawEnv, 0o600); err != nil {
		return fmt.Errorf("conformance harness probe write environment: %w", err)
	}
	inputPath := strings.TrimSpace(os.Getenv(ingestConformanceTrustedInEnv))
	if inputPath == "" {
		return fmt.Errorf("probe started: conformance harness probe missing trusted input")
	}
	rawInput, err := os.ReadFile(inputPath)
	if err != nil {
		return fmt.Errorf("probe started: conformance harness probe read trusted input: %w", err)
	}
	var values map[string]string
	if err := json.Unmarshal(rawInput, &values); err != nil {
		return fmt.Errorf("probe started: conformance harness probe decode trusted input: %w", err)
	}
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	diagnostics := make([]string, 0, len(keys))
	for _, key := range keys {
		diagnostics = append(diagnostics, key+"="+values[key])
	}
	return fmt.Errorf("probe started: harness diagnostic %s", strings.Join(diagnostics, " "))
}
