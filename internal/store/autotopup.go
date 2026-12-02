package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"mchost/internal/store/sqlc"
)

// ErrAutoTopUpNotConfigured: у аккаунта ещё нет строки настроек — вызывающий
// подставляет дефолты (enabled=false, $1/$5/$20) сам.
var ErrAutoTopUpNotConfigured = errors.New("auto top-up not configured")

// AutoTopUpSettings — настройки автопополнения одного аккаунта (спека §3).
type AutoTopUpSettings struct {
	AccountID          string
	Enabled            bool
	ThresholdMicros    int64
	AmountMicros       int64
	MonthlyCapMicros   int64
	LastTriggeredAt    time.Time // zero = никогда не срабатывало
	EpisodeNoticeCount int
}

func (s *Store) GetAutoTopUpSettings(ctx context.Context, accountID string) (AutoTopUpSettings, error) {
	r, err := s.q.GetAutoTopUpSettings(ctx, accountID)
	if errors.Is(err, pgx.ErrNoRows) {
		return AutoTopUpSettings{}, ErrAutoTopUpNotConfigured
	}
	if err != nil {
		return AutoTopUpSettings{}, err
	}
	out := AutoTopUpSettings{
		AccountID:          r.AccountID,
		Enabled:            r.Enabled,
		ThresholdMicros:    r.ThresholdMicros,
		AmountMicros:       r.AmountMicros,
		MonthlyCapMicros:   r.MonthlyCapMicros,
		EpisodeNoticeCount: int(r.EpisodeNoticeCount),
	}
	if r.LastTriggeredAt.Valid {
		out.LastTriggeredAt = r.LastTriggeredAt.Time
	}
	return out, nil
}

func (s *Store) UpsertAutoTopUpSettings(ctx context.Context, a AutoTopUpSettings) error {
	return s.q.UpsertAutoTopUpSettings(ctx, sqlc.UpsertAutoTopUpSettingsParams{
		AccountID:        a.AccountID,
		Enabled:          a.Enabled,
		ThresholdMicros:  a.ThresholdMicros,
		AmountMicros:     a.AmountMicros,
		MonthlyCapMicros: a.MonthlyCapMicros,
	})
}

// AutoTopUpCandidate — включённый аккаунт с балансом ниже порога (один тик воркера).
type AutoTopUpCandidate struct {
	AccountID        string
	ThresholdMicros  int64
	AmountMicros     int64
	MonthlyCapMicros int64
	BalanceMicros    int64
}

func (s *Store) ListAutoTopUpCandidates(ctx context.Context) ([]AutoTopUpCandidate, error) {
	rows, err := s.q.ListAutoTopUpCandidates(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]AutoTopUpCandidate, 0, len(rows))
	for _, r := range rows {
		out = append(out, AutoTopUpCandidate{
			AccountID: r.AccountID, ThresholdMicros: r.ThresholdMicros,
			AmountMicros: r.AmountMicros, MonthlyCapMicros: r.MonthlyCapMicros,
			BalanceMicros: r.BalanceMicros,
		})
	}
	return out, nil
}

// ClaimAutoTopUpTrigger атомарно «забирает» срабатывание: cooldown 24h и
// эпизод-кап 3 проверяются в самом UPDATE (optimistic claim, образец
// CompleteReferral) — двойной тик не даёт двух писем.
func (s *Store) ClaimAutoTopUpTrigger(ctx context.Context, accountID string) (bool, error) {
	n, err := s.q.ClaimAutoTopUpTrigger(ctx, accountID)
	return n == 1, err
}

// ResetAutoTopUpEpisodes лениво закрывает low-balance эпизоды: у кого баланс
// снова >= порога — счётчик писем в 0 (спека §4/§8.2; без связи с payments).
func (s *Store) ResetAutoTopUpEpisodes(ctx context.Context) error {
	return s.q.ResetAutoTopUpEpisodes(ctx)
}

// CountAutoTopUpNoticesMonth — сколько autotopup-писем уже отправлено в текущем
// календарном месяце (месячный кап рельса 1 меряется письмами × amount).
func (s *Store) CountAutoTopUpNoticesMonth(ctx context.Context, accountID string) (int64, error) {
	return s.q.CountAutoTopUpNoticesMonth(ctx, accountID)
}

// WalletBurn7d — суммарный отток кошелька за последние 7 UTC-суток (metered
// accrual + flat-charges) + число активных дней (гейт честного empty-state
// прогноза: тайл только при >= 3). Отдельный flat-план дренирует тот же
// кошелёк (ProcessFlatCharge, billing.go) — прогноз должен учитывать оба рельса,
// иначе runway завышен для аккаунтов с flat-сервером.
func (s *Store) WalletBurn7d(ctx context.Context, accountID string) (int64, int32, error) {
	r, err := s.q.WalletBurn7d(ctx, accountID)
	if err != nil {
		return 0, 0, err
	}
	return r.BurnMicros, r.ActiveDays, nil
}
