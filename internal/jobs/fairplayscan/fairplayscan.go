// Package fairplayscanJob wires the fair play address scan into River.
package fairplayscanJob

import (
	"context"

	"github.com/riverqueue/river"

	jobsModel "github.com/cybericebox/backend/internal/model/jobs"
)

type IUseCase interface{ ScanFairplayAddresses(context.Context) error }

type worker struct {
	river.WorkerDefaults[jobsModel.FairplayScanArgs]
	uc IUseCase
}

func (w *worker) Work(ctx context.Context, _ *river.Job[jobsModel.FairplayScanArgs]) error {
	return w.uc.ScanFairplayAddresses(ctx)
}

func NewWorker(uc IUseCase) *worker { return &worker{uc: uc} }
