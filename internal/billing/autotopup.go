package billing

import (
	"context"
	"fmt"
	"log"
	"time"

	"mchost/internal/store"
)

// Auto top-up, рельс 1 (email-link) — спека 2026-07-03-auto-topup-design.md.
// Дефолты юзерских настроек (§8.1); панель префиллит их, сервер валидирует.
const (
	DefaultAutoTopUpThresholdMicros = int64(1_000_000)  // $1
	DefaultAutoTopUpAmountMicros    = int64(5_000_000)  // $5
	DefaultAutoTopUpCapMicros       = int64(20_000_000) // $20/мес
)

// AutoTopUpAllowedAmounts — серверная истина допустимых сумм авто-пополнения:
// свой собственный фиксированный набор ($5/$10/$20), НЕ связанный с ручным
// top-up'ом — тот теперь принимает произвольную сумму $5–$100 (custom top-up).
var AutoTopUpAllowedAmounts = []int64{5_000_000, 10_000_000, 20_000_000}

// RechargeExecutor — свапаемый рельс (§5): v1 email-link, v2 (за конфигом,
// после research Paddle capability) — настоящий charge. balanceMicros — реальный
// баланс на момент срабатывания: честный копирайт письма обязан его показывать.
type RechargeExecutor interface {
	Execute(ctx context.Context, accountID string, amountMicros, balanceMicros int64) error
}

// NotificationInserter — узкий срез store под executor (fake-able без БД).
type NotificationInserter interface {
	InsertNotification(ctx context.Context, n store.Notification) error
}

// EmailLinkExecutor пишет outbox-строку autotopup_link; письмо/DM шлют
// существующие воркеры outbox'а. DedupKey даёт максимум 1 письмо/UTC-день —
// второй пояс к claim-cooldown'у воркера.
type EmailLinkExecutor struct {
	St  NotificationInserter
	Now func() time.Time // nil = time.Now
}

func (e *EmailLinkExecutor) Execute(ctx context.Context, accountID string, amountMicros, balanceMicros int64) error {
	now := time.Now
	if e.Now != nil {
		now = e.Now
	}
	day := now().UTC().Format("2006-01-02")
	return e.St.InsertNotification(ctx, store.Notification{
		AccountID: accountID,
		Kind:      "autotopup_link",
		DedupKey:  "autotopup:" + accountID + ":" + day,
		Payload: map[string]string{
			"amountMicros":  fmt.Sprintf("%d", amountMicros),
			"balanceMicros": fmt.Sprintf("%d", balanceMicros),
			"amountUsd":     microsToUsdString(amountMicros),
			"balanceUsd":    microsToUsdString(balanceMicros),
		},
	})
}

// microsToUsdString — µ$ → "X.YY" целочисленно (без float; формат как
// balanceUsd у low_balance-нотификаций).
func microsToUsdString(micros int64) string {
	neg := ""
	if micros < 0 {
		neg = "-"
		micros = -micros
	}
	cents := (micros + 5000) / 10000
	return fmt.Sprintf("%s%d.%02d", neg, cents/100, cents%100)
}

// AutoTopUpStore — срез store под воркер; *store.Store удовлетворяет as-is.
type AutoTopUpStore interface {
	ListAutoTopUpCandidates(ctx context.Context) ([]store.AutoTopUpCandidate, error)
	ClaimAutoTopUpTrigger(ctx context.Context, accountID string) (bool, error)
	ResetAutoTopUpEpisodes(ctx context.Context) error
	CountAutoTopUpNoticesMonth(ctx context.Context, accountID string) (int64, error)
	EmailVerified(ctx context.Context, accountID string) (bool, error)
	CountServersByAccount(ctx context.Context, accountID string) (int64, error)
}

// AutoTopUp — фоновый воркер рельса 1. Отдельный от Meter/FlatBiller: их
// SetOnTick — одиночные слоты под HC-пингеры, а enforcement-петля не должна
// зависеть от письмоотправки (fail-open, спека §4). Покрывает metered и flat.
type AutoTopUp struct {
	st       AutoTopUpStore
	exec     RechargeExecutor
	interval time.Duration
	onTick   func()
}

func NewAutoTopUp(st AutoTopUpStore, exec RechargeExecutor, interval time.Duration) *AutoTopUp {
	return &AutoTopUp{st: st, exec: exec, interval: interval}
}

// SetOnTick — dead-man-switch хук (ADR-0030), фаерит после успешного свипа.
func (a *AutoTopUp) SetOnTick(fn func()) { a.onTick = fn }

func (a *AutoTopUp) Run(ctx context.Context) {
	t := time.NewTicker(a.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			a.tick(ctx)
		}
	}
}

func (a *AutoTopUp) tick(ctx context.Context) {
	// Ленивое закрытие эпизодов — до выборки кандидатов, чтобы пополнившийся
	// аккаунт начинал следующий эпизод с чистым счётчиком.
	if err := a.st.ResetAutoTopUpEpisodes(ctx); err != nil {
		log.Printf("autotopup: reset episodes: %v", err)
	}
	cands, err := a.st.ListAutoTopUpCandidates(ctx)
	if err != nil {
		log.Printf("autotopup: list candidates: %v", err)
		return // неуспешный свип — без onTick
	}
	for _, c := range cands {
		if !a.eligible(ctx, c) {
			continue
		}
		ok, err := a.st.ClaimAutoTopUpTrigger(ctx, c.AccountID)
		if err != nil {
			log.Printf("autotopup: claim %s: %v", c.AccountID, err)
			continue
		}
		if !ok {
			continue // cooldown/эпизод-кап/выключили под гонку — молча
		}
		if err := a.exec.Execute(ctx, c.AccountID, c.AmountMicros, c.BalanceMicros); err != nil {
			// Fail-open (§4): claim уже потрачен (1 попытка/сутки) — только лог.
			log.Printf("autotopup: execute %s: %v", c.AccountID, err)
		}
	}
	if a.onTick != nil {
		a.onTick()
	}
}

// eligible — гейты ДО claim'а (спека §4): verified-email, есть хоть один
// сервер, месячный кап (письма × amount < cap). Ошибка любого гейта = skip
// с логом (fail-closed на отправку, fail-open на биллинг).
func (a *AutoTopUp) eligible(ctx context.Context, c store.AutoTopUpCandidate) bool {
	v, err := a.st.EmailVerified(ctx, c.AccountID)
	if err != nil || !v {
		if err != nil {
			log.Printf("autotopup: verified check %s: %v", c.AccountID, err)
		}
		return false
	}
	n, err := a.st.CountServersByAccount(ctx, c.AccountID)
	if err != nil || n == 0 {
		if err != nil {
			log.Printf("autotopup: server count %s: %v", c.AccountID, err)
		}
		return false
	}
	sent, err := a.st.CountAutoTopUpNoticesMonth(ctx, c.AccountID)
	if err != nil {
		log.Printf("autotopup: month count %s: %v", c.AccountID, err)
		return false
	}
	if sent*c.AmountMicros >= c.MonthlyCapMicros {
		return false
	}
	return true
}
