package voicetype

import (
	"context"
	"errors"
	"time"
)

// IBus cannot confirm target delivery if sending CommitText or the subsequent
// daemon barrier fails. Never retry such submissions automatically.
var errIBusDeliveryUncertain = errors.New("IBus could not confirm submission")

func insertText(ctx context.Context, text string) error {
	_, err := insertTextTimed(ctx, text, nil)
	return err
}
func insertTextTimed(ctx context.Context, text string, timings *dictationTiming) (submitted bool, err error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := validateInsertionText(text); err != nil {
		return false, err
	}
	inserter, err := NewTextInserter(ctx, InsertBackendIBus)
	if err != nil {
		return false, err
	}
	defer func() {
		err = errors.Join(err, inserter.Close())
		if timings != nil {
			timings.InsertionCleanupCompleted = time.Now()
		}
	}()
	err = submitText(ctx, inserter, text, func() {
		submitted = true
		if timings != nil {
			timings.InsertionSubmitted = time.Now()
		}
	})
	return submitted, err
}

// The IBus backend reports the actual CommitText send before its daemon barrier
// and engine restoration. Other backends report successful submission on return.
func submitText(ctx context.Context, inserter TextInserter, text string, submitted func()) error {
	if timed, ok := inserter.(interface {
		InsertWithSubmission(context.Context, string, func()) error
	}); ok {
		return timed.InsertWithSubmission(ctx, text, submitted)
	}
	err := inserter.Insert(ctx, text)
	if err == nil && submitted != nil {
		submitted()
	}
	return err
}
