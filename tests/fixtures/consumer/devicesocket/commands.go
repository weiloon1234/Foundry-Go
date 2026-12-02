package devicesocket

import (
	"context"
	"errors"
	"time"

	"foundry.test/consumer/devicesocket/wire"
)

var errRetired = errors.New("worker session has retired")

// live returns the current authorized connection with the lock held.
func (w *Workers) live(id WorkerID) *session {
	r := w.rows[id]
	if r == nil || !r.allowed || r.current == nil || !time.Now().Before(r.current.until) {
		return nil
	}
	return r.current
}

// RequestSample gives a worker a single outstanding, time-limited challenge.
func (w *Workers) RequestSample(ctx context.Context, id WorkerID) error {
	request := wire.SampleRequest{Challenge: token()}
	frame, err := wire.CoordinatorFrameFromRequest(request)
	if err != nil {
		return err
	}
	w.mu.Lock()
	p := w.live(id)
	if p == nil || (p.request.Challenge != "" && time.Now().Before(p.requestUntil)) {
		w.mu.Unlock()
		return errors.New("sample request unavailable")
	}
	p.request = request
	p.requestUntil = time.Now().Add(time.Minute)
	w.mu.Unlock()
	if err = p.socket.Send(ctx, frame); err != nil {
		w.mu.Lock()
		if p.request == request {
			p.request = wire.SampleRequest{}
		}
		w.mu.Unlock()
	}
	return err
}

type offer struct{ id string }

// Offer sends to the originating session and holds its reservation until receipt.
func (w *Workers) Offer(ctx context.Context, id WorkerID, job string) error {
	w.mu.Lock()
	p := w.live(id)
	record := w.orders[job]
	if p == nil || p.order != nil || record == nil || record.worker != id || !record.confirmed.IsZero() {
		w.mu.Unlock()
		return errors.New("work offer unavailable")
	}
	reservation := &offer{job}
	p.order = reservation
	w.mu.Unlock()
	frame, err := wire.CoordinatorFrameFromOffer(wire.WorkOrder{ID: job})
	if err == nil {
		err = p.socket.Send(ctx, frame)
	}
	if err != nil {
		w.mu.Lock()
		if p.order == reservation {
			p.order = nil
		}
		w.mu.Unlock()
	}
	return err
}

func (w *Workers) handle(ctx context.Context, key SessionKey, in wire.WorkerFrame, reply Reply) (wire.ErrorCode, error) {
	w.mu.Lock()
	p := w.live(key.Worker)
	if p == nil || p.key != key {
		w.mu.Unlock()
		return "", errRetired
	}
	public := w.rows[key.Worker].Public
	w.mu.Unlock()
	switch in.Kind() {
	case wire.WorkerFrameReceiptKind:
		receipt, _ := in.Receipt()
		proof := []byte("work/receipt\n" + key.Connection + "\n" + receipt.ID)
		if !verify(public, proof, receipt.Signature) {
			return wire.InvalidReport, nil
		}
		confirm := wire.Receipt{ID: receipt.ID, Signature: w.sign([]byte("work/confirm\n" + string(key.Worker) + "\n" + receipt.ID))}
		frame, err := wire.CoordinatorFrameFromConfirm(confirm)
		if err != nil {
			return "", err
		}
		w.mu.Lock()
		if w.live(key.Worker) != p {
			w.mu.Unlock()
			return "", errRetired
		}
		record := w.orders[receipt.ID]
		if record == nil || record.worker != key.Worker {
			w.mu.Unlock()
			return wire.ChallengeConflict, nil
		}
		if record.confirmed.IsZero() {
			if p.order == nil || p.order.id != receipt.ID {
				w.mu.Unlock()
				return wire.ChallengeConflict, nil
			}
			w.rows[key.Worker].completed++
			record.confirmed = frame
			p.order = nil
		}
		frame = record.confirmed
		w.mu.Unlock()
		return "", reply(ctx, frame)
	case wire.WorkerFrameReportKind, wire.WorkerFrameResultKind:
		body, report := in.Report()
		if !report {
			body, _ = in.Result()
		}
		data, err := decodeSignedBytes(body.Body)
		if err != nil {
			return wire.InvalidReport, nil
		}
		workerDomain, ackDomain := "worker/result", "coordinator/result-ack"
		identity := key.Connection + "\n"
		if report {
			workerDomain, ackDomain = "worker/report", "coordinator/report-ack"
			identity += body.Challenge + "\n"
		}
		signed := func(domain string) []byte {
			return append([]byte(domain+"\n"+identity), data...)
		}
		if !verify(public, signed(workerDomain), body.Signature) {
			return wire.InvalidReport, nil
		}
		w.mu.Lock()
		if w.live(key.Worker) != p {
			w.mu.Unlock()
			return "", errRetired
		}
		if report {
			if p.request.Challenge == "" || p.request.Challenge != body.Challenge || !time.Now().Before(p.requestUntil) {
				w.mu.Unlock()
				return wire.ChallengeConflict, nil
			}
			p.request = wire.SampleRequest{}
		}
		w.mu.Unlock()
		ack := wire.Ack{Signature: w.sign(signed(ackDomain))}
		var frame wire.CoordinatorFrame
		if report {
			frame, err = wire.CoordinatorFrameFromAck(ack)
		} else {
			frame, err = wire.CoordinatorFrameFromResult(ack)
		}
		if err != nil {
			return "", err
		}
		return "", reply(ctx, frame)
	default:
		return wire.InvalidMessage, nil
	}
}
