package nginxchange

import (
	"context"
	"testing"

	"github.com/luoye663/nxpanel/internal/agentclient"
	"github.com/luoye663/nxpanel/internal/app"
)

type unconfirmedAgent struct {
	request *agentclient.TransactionRequest
}

func (a *unconfirmedAgent) ApplyTransaction(_ context.Context, r *agentclient.TransactionRequest) (*agentclient.TransactionResponse, error) {
	a.request = r
	return nil, nil
}

type failureAudit struct{ id, status, code string }

func (a *failureAudit) UpdateError(id, status, code, message, stderr string) error {
	a.id, a.status, a.code = id, status, code
	return nil
}

func TestUnconfirmedTransactionFailsAndIsAudited(t *testing.T) {
	var agent unconfirmedAgent
	var audit failureAudit
	change := Write("/panel/site.conf", []byte("server {}"), 0644)
	change.ExpectedHash = "original"
	err := Apply(t.Context(), &agent, &audit, "op", []agentclient.FileChangeRequest{change}, false, "保存失败: ")
	if err == nil || audit.id != "op" || audit.status != "failed" || audit.code != app.ErrAgentUnavailable {
		t.Fatalf("未确认的事务应记录失败: %v %+v", err, audit)
	}
	r := agent.request
	if r.OperationID != "op" || !r.TestNginx || r.ReloadNginx || len(r.Changes) != 1 || r.Changes[0] != change {
		t.Fatalf("事务参数不一致: %+v", r)
	}
}
