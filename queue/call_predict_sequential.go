package queue

import (
	"fmt"

	"github.com/webitel/call_center/model"
)

// runParkSequential dials the member's communications one after another within
// one attempt (payload.sequential_communications), in priority order, until a
// person answers.
//
// Each call is a separate member leg with its own call id, all linked to the
// attempt. Communications without a free resource are skipped by the database
// and written to the attempt's communication_trail. Every call except the last
// one is accounted when the attempt moves to the next communication; the last
// one is accounted when the attempt finishes, as in the regular mode.
func (queue *PredictCallQueue) runParkSequential(attempt *Attempt) {
	tried := make([]int, 0, 1)
	called := false

	for {
		if called && (attempt.Canceled() || attempt.Context.Err() != nil) {
			// the queue stopped or the attempt was canceled: the next communication is not dialed
			attempt.Log("sequential: canceled, stop dialing communications")
			queue.finishSequential(attempt)
			return
		}

		flip, err := queue.queueManager.FlipAttemptCommunication(attempt, tried, called)
		if err != nil {
			attempt.Log(fmt.Sprintf("sequential: flip communication error: %s", err.Error()))
			if called {
				queue.finishSequential(attempt)
			} else {
				queue.queueManager.SetAttemptAbandonedWithParams(attempt, queue.MaxAttempts, queue.WaitBetweenRetries, nil)
				queue.queueManager.LeavingMember(attempt)
			}
			return
		}

		if flip.CommunicationIdx == nil {
			if called {
				queue.finishSequential(attempt)
			} else {
				// nothing could be dialed: the attempt is not counted, the member waits for the next retry
				attempt.Log(fmt.Sprintf("sequential: no communication with a free resource, skipped %v", flip.Skipped))
				queue.queueManager.SetAttemptNoResources(attempt, queue.WaitBetweenRetries)
				queue.queueManager.LeavingMember(attempt)
			}
			return
		}

		tried = append(tried, *flip.CommunicationIdx)
		if len(flip.Skipped) > 0 {
			attempt.Log(fmt.Sprintf("sequential: skipped communications %v", flip.Skipped))
		}

		answered, appErr := queue.dialCommunication(attempt)
		if appErr != nil {
			attempt.Log(appErr.Error())
			if called {
				// the member was already dialed in this attempt: finish it as any unanswered attempt
				queue.finishSequential(attempt)
			} else {
				// TODO
				queue.queueManager.SetAttemptAbandonedWithParams(attempt, queue.MaxAttempts, queue.WaitBetweenRetries, nil)
				queue.queueManager.LeavingMember(attempt)
			}
			return
		}

		if answered {
			return
		}

		called = true
	}
}

// dialCommunication makes one member call to the attempt's current
// communication. true means a person answered and the call was handed to the
// agents (runOfferingAgents now owns the attempt).
func (queue *PredictCallQueue) dialCommunication(attempt *Attempt) (bool, *model.AppError) {
	dst := attempt.resource.Gateway().Endpoint(attempt.Destination())
	callerIdNumber := attempt.Display()

	attempt.Log(fmt.Sprintf("JOINED communication %d", attempt.CommunicationIdx()))

	callRequest := queue.memberCallRequest(attempt, dst, callerIdNumber)

	if err := attempt.resource.Take(attempt.Cancel()); err != nil { // rps
		return false, err
	}

	callRequest.Variables = model.UnionStringMaps(
		callRequest.Variables,
		attempt.resource.Variables(),
		attempt.resource.Gateway().Variables(),
	)

	attempt.Log("make member call")

	mCall, err := queue.queueManager.callManager.NewCall(callRequest)
	if err != nil {
		return false, err
	}

	queue.setupMemberCall(attempt, mCall, callRequest, true)

	attempt.memberChannel = mCall
	mCall.Invite()

	return queue.waitMemberAnswer(attempt, mCall), nil
}

// finishSequential finishes an attempt whose dialed communications were not
// answered. The after-distribute schema runs once for the whole attempt; its
// "retry" (another resource for the same number) does not apply here, since
// the attempt has already gone through the member's communications.
func (queue *PredictCallQueue) finishSequential(attempt *Attempt) {
	if res, ok := attempt.AfterDistributeSchema(); ok {
		if res.Status == AttemptResultSuccess {
			queue.queueManager.SetAttemptSuccess(attempt, res.Variables)
		} else {
			if res.Type == model.SchemaResultTypeRetry {
				attempt.Log("sequential: retry result of the schema is ignored")
			}
			queue.queueManager.SetAttemptAbandonedWithParams(attempt, attempt.maxAttempts, attempt.waitBetween, res.Variables)
		}
	} else {
		queue.queueManager.SetAttemptAbandonedWithParams(attempt, queue.MaxAttempts, queue.WaitBetweenRetries, nil)
	}

	queue.queueManager.LeavingMember(attempt)
}
