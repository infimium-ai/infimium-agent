package planning

import (
	"sync"
	"time"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
)

// ApprovalCertificate is an opaque single-use proof of snapshot freshness.
type ApprovalCertificate struct {
	opaque int
}

type approvalProof struct {
	id       string
	revision int
	snapshot string
	expires  int64
}

var (
	certMu       sync.Mutex
	certificates = map[*ApprovalCertificate]approvalProof{}
)

func VerifySnapshotApproval(snapshots *PlanningSnapshots, snapshot *PlanningSnapshot, id string, revision int) (*ApprovalCertificate, error) {
	if err := snapshots.AssertCurrent(snapshot); err != nil {
		return nil, err
	}
	cert := &ApprovalCertificate{}
	certMu.Lock()
	certificates[cert] = approvalProof{
		id:       id,
		revision: revision,
		snapshot: snapshot.ID,
		expires:  time.Now().UnixMilli() + 5000,
	}
	certMu.Unlock()
	return cert, nil
}

func ConsumeSnapshotApproval(cert *ApprovalCertificate, m *model.Map) bool {
	if cert == nil || m == nil || m.PlanningSnapshot == nil {
		return false
	}
	certMu.Lock()
	proof, ok := certificates[cert]
	delete(certificates, cert)
	certMu.Unlock()
	return ok &&
		proof.expires >= time.Now().UnixMilli() &&
		proof.id == m.ID &&
		proof.revision == m.Revision &&
		proof.snapshot == m.PlanningSnapshot.ID
}
