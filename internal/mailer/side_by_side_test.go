package mailer_test

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/skylab-kulubu/skynotify-backend/internal/consent"
	"github.com/skylab-kulubu/skynotify-backend/internal/mailer"
)

// Two processes send while core is asked again and again in the background, and
// callers count, resolve inbox accounts and send test mails at the same time:
// everyone gets each send's mail once, and a stop in the middle of it all is
// clean. Run it with -race.
func TestTheGatesHoldWhileEverythingRunsAtOnce(t *testing.T) {
	captureMailerLogs(t)
	const people, workers = 120, 8
	ctx := context.Background()
	db := suppressionQueue(t)
	verdicts := preferenceCore()
	consents := &fakeConsents{accounts: map[string]bool{}, members: map[string]bool{}, subs: map[string]string{}, pause: 2 * time.Millisecond,
		audiences: map[string][]consent.Item{}}
	recipients := make([]mailer.RecipientInfo, people)
	for i := range recipients {
		address, sub := manyAddress(i), uuid.NewString()
		verdicts.accounts[address], consents.subs[address] = sub, sub
		consents.accounts[address], consents.members[address] = true, true
		recipients[i] = mailer.RecipientInfo{FullName: "Uye", Email: address}
	}

	sent := &deliveries{}
	processes := make([]mailer.Transactional, 2)
	for i := range processes {
		m := mailer.NewMailer(db, startFakeSMTP(t).config(), mailer.SenderOn, purposesOn(),
			mailer.WithPreferenceGate(mailer.PreferenceGate{On: true, Core: verdicts, Links: skynotifyLinks(t)}),
			mailer.WithConsentGate(mailer.ConsentGate{Promotional: true, ListConsent: true, Core: consents}))
		// Answers last so little that core is asked throughout the sends.
		mailer.SetPreferenceTiming(m, 300*time.Millisecond, 2*time.Second, time.Second, 0, nil)
		mailer.SetConsentTiming(m, 300*time.Millisecond, 2*time.Second, time.Second, 0, nil)
		mailer.SetDeliver(m, sent.deliver)
		processes[i] = m
	}
	tasks := map[uuid.UUID]bool{}
	for range 2 {
		tasks[enqueueToForm(t, db, processes[0], initialTemplate, duyuruSend(true), recipients...)] = true
	}
	queueing := len(verdicts.calls())

	done := make(chan struct{})
	var callers sync.WaitGroup
	var calls [6]atomic.Int64
	// During one run no two calls name the same new address: core is asked each time.
	call := func(kind int, every time.Duration, do func(i int, m mailer.Transactional) error) {
		for c := range 2 {
			callers.Go(func() {
				for i := c; ; i += 2 {
					select {
					case <-done:
						return
					case <-time.After(every):
					}
					if err := do(i, processes[i/2%2]); err != nil {
						t.Errorf("call %d of kind %d: %v", i, kind, err)
						return
					}
					calls[kind].Add(1)
				}
			})
		}
	}
	count := func(kind string, commercialAbsent bool) func(i int, m mailer.Transactional) error {
		return func(i int, m mailer.Transactional) error {
			to := append(answeredWith(fmt.Sprintf("%s%d@example.com", kind, i)), recipients[i%people])
			got, err := m.CountSkips(ctx, mailer.SkipCountParams{SentBy: laneSender, TemplateID: initialTemplate,
				BodyVariables: []byte(`{}`), Recipients: to, Purpose: duyuruSend(commercialAbsent)})
			if err == nil && (got.Recipients != 2 || len(got.Unknown) != 0) {
				err = fmt.Errorf("counted %+v", got)
			}
			return err
		}
	}
	call(0, time.Millisecond, count("say", true))
	call(1, time.Millisecond, count("tanitim", false))
	call(2, time.Millisecond, func(i int, m mailer.Transactional) error {
		_, err := m.ResolveInboxAccounts(ctx, duyuruSend(true), append(answeredWith(fmt.Sprintf("kutu%d@example.com", i)), recipients[i%people]))
		return err
	})
	call(3, time.Millisecond, func(_ int, m mailer.Transactional) error {
		m.Prometheus()
		m.Wake()
		return nil
	})
	// Someone without an account leaves: whose the address is must be asked too.
	call(4, 100*time.Millisecond, func(i int, _ mailer.Transactional) error {
		_, err := db.Conn.Exec(ctx, `INSERT INTO mail_unsubscribes (address, stream, source) VALUES ($1, 'duyuru', 'link')`, fmt.Sprintf("ayrilan%d@example.com", i))
		return err
	})
	call(5, 20*time.Millisecond, func(i int, m mailer.Transactional) error {
		if i >= mailer.TestMailsPerHour {
			return nil
		}
		mail := testMail(initialTemplate, duyuruSend(true), recipients[i].Email)
		mail.Sample.FullName = "Ornek" // the template slices the name's first byte
		_, err := m.SendTest(ctx, mail)
		return err
	})

	for _, m := range processes {
		startMailer(t, m, workers)
	}
	tasks[enqueueToForm(t, db, processes[1], initialTemplate, duyuruSend(true), recipients...)] = true

	mails := func() (total int, twice []string) {
		seen := map[string]bool{}
		for _, job := range sent.all() {
			if !tasks[job.TaskID] {
				continue // a test mail's
			}
			key := job.TaskID.String() + " " + job.RecipientEmail
			if seen[key] {
				twice = append(twice, key)
			}
			seen[key] = true
		}
		return len(seen), twice
	}
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		total, _ := mails()
		if total == people*len(tasks) {
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("%d mails, want %d", total, people*len(tasks))
			break
		}
	}
	// A stop while another send is under way and the callers go on.
	enqueueToForm(t, db, processes[0], initialTemplate, duyuruSend(true), recipients...)
	time.Sleep(30 * time.Millisecond)
	var stops sync.WaitGroup
	for _, m := range processes {
		stops.Go(func() {
			if err := stopWithin(t, m, 20*time.Second); err != nil {
				t.Errorf("Stop: %v", err)
			}
		})
	}
	stops.Wait()
	close(done)
	callers.Wait()
	for _, m := range processes {
		mailer.WaitConsentFetches(m)
		mailer.WaitPreferenceFetches(m)
	}

	if _, twice := mails(); len(twice) != 0 {
		t.Errorf("mailed twice: %v", twice)
	}
	for kind := range calls {
		if calls[kind].Load() == 0 {
			t.Errorf("no call of kind %d ran beside the sends", kind)
		}
	}
	asked := len(verdicts.calls()) - queueing
	t.Logf("calls beside the sends: %d counts, %d promotional counts, %d inbox, %d metrics, %d closures, %d tests; core asked %d times about preferences, %d about consents",
		calls[0].Load(), calls[1].Load(), calls[2].Load(), calls[3].Load(), calls[4].Load(), calls[5].Load(), asked, len(consents.calls()))
}
