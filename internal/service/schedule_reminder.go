package service

import (
	"context"
	"log"
	"time"

	"github.com/kuaizu-team/kuaizu-service/internal/repository"
)

// Drain full batches faster during the five-minute all-day reminder window.
func scheduleScanDelay(rows int) time.Duration {
	if rows == repository.ScheduleReminderBatchSize {
		return 5 * time.Second
	}
	return 30 * time.Second
}

func (s *MessageService) StartScheduleReminders(ctx context.Context) {
	go func() {
		repo := repository.NewScheduleRepository(s.repo.DB())
		ticker := time.NewTicker(scheduleScanDelay(0))
		defer ticker.Stop()
		for {
			ids, err := repo.DueReminders(ctx, repository.ScheduleNow())
			if err != nil {
				log.Printf("schedule reminder scan: %v", err)
			}
			ticker.Reset(scheduleScanDelay(len(ids)))
			for _, id := range ids {
				if ctx.Err() != nil {
					return
				}
				s.queueScheduleReminder(ctx, id)
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
}

func (s *MessageService) DispatchImportedReminders(uid int) {
	s.dispatchUserReminders(uid, true)
}

// One bounded scan per committed import or manual subscription.
func (s *MessageService) dispatchUserReminders(uid int, importedOnly bool) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ids, err := repository.NewScheduleRepository(s.repo.DB()).DueUserReminders(ctx, uid, repository.ScheduleNow(), importedOnly)
		if err != nil {
			log.Printf("user reminder scan: %v", err)
			return
		}
		for _, id := range ids {
			if ctx.Err() != nil {
				return
			}
			s.queueScheduleReminder(ctx, id)
		}
	}()
}

func (s *MessageService) DispatchScheduleReminder(id int64) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s.queueScheduleReminder(ctx, id)
	}()
}

func (s *MessageService) queueScheduleReminder(ctx context.Context, id int64) {
	delivery, err := repository.NewScheduleRepository(s.repo.DB()).QueueDueReminder(ctx, id, repository.ScheduleNow())
	if err != nil {
		log.Printf("schedule reminder %d: %v", id, err)
		return
	}
	s.DispatchCommittedSubscribe(delivery)
}
