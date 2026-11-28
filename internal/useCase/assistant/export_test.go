package assistant

// AfterAnswer sets a function that runs after the answer of an outbox request was sent and before its slot is freed.
func (u *UseCase) AfterAnswer(fn func(requestID string)) { u.afterAnswer = fn }
