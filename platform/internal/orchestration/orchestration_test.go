package orchestration

import (
	"context"
	"testing"
	"time"

	. "github.com/onsi/gomega"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/api/workflowservice/v1"
	"go.temporal.io/sdk/testsuite"
	"google.golang.org/grpc"
)

func TestPingStaysOpenForTheWait(t *testing.T) {
	g := NewWithT(t)
	env := (&testsuite.WorkflowTestSuite{}).NewTestWorkflowEnvironment()
	start := env.Now()
	env.ExecuteWorkflow(Ping, time.Hour)

	var got string
	g.Expect(env.GetWorkflowResult(&got)).To(Succeed())
	g.Expect(got).To(Equal("pong"))
	g.Expect(env.Now().Sub(start)).To(BeNumerically(">=", time.Hour))
}

type fakeService struct {
	workflowservice.WorkflowServiceClient
	err error
}

func (f fakeService) RegisterNamespace(context.Context, *workflowservice.RegisterNamespaceRequest, ...grpc.CallOption) (*workflowservice.RegisterNamespaceResponse, error) {
	return nil, f.err
}

func TestEnsureNamespace(t *testing.T) {
	g := NewWithT(t)
	g.Expect(EnsureNamespace(t.Context(), fakeService{})).To(Succeed())
	g.Expect(EnsureNamespace(t.Context(), fakeService{err: serviceerror.NewNamespaceAlreadyExists("exists")})).To(Succeed())
	g.Expect(EnsureNamespace(t.Context(), fakeService{err: serviceerror.NewUnavailable("down")})).To(MatchError(ContainSubstring("down")))
}
