package planning

import (
	"errors"

	"github.com/infimium-ai/infimium-agent/rdt/internal/model"
	"github.com/infimium-ai/infimium-agent/rdt/internal/ollama"
)

type ReviewJob struct {
	Inspected         []TraceItem
	Packet            map[string]any
	RunDesignReview   func(attempt int, prepareOnly bool) (*ResolvedAssessment, error)
	RunBehaviorReview func(attempt int, prepareOnly bool) (*ResolvedAssessment, error)
}

func PrepareReviewBatches(requirements []model.Requirement, createJob func([]model.Requirement) *ReviewJob, batchSize int) ([]*ReviewJob, error) {
	if batchSize == 0 {
		batchSize = 2
	}
	if batchSize < 1 || batchSize > 4 {
		return nil, errors.New("Invalid review batch size.")
	}
	var jobs []*ReviewJob
	var prepare func(batch []model.Requirement) error
	prepare = func(batch []model.Requirement) error {
		job := createJob(batch)
		_, err := job.RunDesignReview(0, true)
		if err == nil && job.RunBehaviorReview != nil {
			_, err = job.RunBehaviorReview(0, true)
		}
		if err != nil {
			var pse *ollama.PlanningStageError
			if errors.As(err, &pse) && pse.Category == "review-capacity" && len(batch) > 1 {
				mid := (len(batch) + 1) / 2
				if err := prepare(batch[:mid]); err != nil {
					return err
				}
				return prepare(batch[mid:])
			}
			return err
		}
		jobs = append(jobs, job)
		return nil
	}
	for start := 0; start < len(requirements); start += batchSize {
		end := min(start+batchSize, len(requirements))
		if err := prepare(requirements[start:end]); err != nil {
			return nil, err
		}
	}
	return jobs, nil
}
