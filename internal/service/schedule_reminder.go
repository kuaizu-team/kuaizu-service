package service

import (
	"context"
	"log"
	"time"

	"github.com/kuaizu-team/kuaizu-service/internal/repository"
)

func (s *MessageService) StartScheduleReminders(ctx context.Context) {
	go func() {
		repo := repository.NewScheduleRepository(s.repo.DB())
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			ids, err := repo.DueReminders(ctx, repository.ScheduleNow())
			if err != nil {
				log.Printf("schedule reminder scan: %v", err)
			}
			for _, id := range ids {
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

// One bounded scan per committed import, including items starting before the next tick.
func (s *MessageService) DispatchImportedReminders(uid int) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		ids, err := repository.NewScheduleRepository(s.repo.DB()).DueImportedReminders(ctx, uid, repository.ScheduleNow())
		if err != nil {
			log.Printf("import reminder scan: %v", err)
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
