"use client";
import { useCallback, useEffect, useRef, useState } from "react";
import { TickChart, chartHeight, type DiagnosticMarker } from "./TickChart";
import { InfoPopover } from "@/components/ui/InfoPopover";
import { windowChips, worstStretchText, hhmm, THIN_SAMPLES_FLOOR, type TickHistoryPayload } from "@/lib/tick-buckets";
import {
  neverReportsP95Tail, paperBelowTickQueryFloor,
  P95_TAIL_ABSENT_BELOW_FLOOR, P95_TAIL_ABSENT_CORE,
} from "@/lib/minecraft";

const WINDOWS: { label: string; hours: number }[] = [
  { label: "1h", hours: 1 },
  { label: "6h", hours: 6 },
  { label: "24h", hours: 24 },
  { label: "7d", hours: 168 },
];

// A minute bucket only changes once a minute by construction (the aggregator
// writes a closed minute), so polling faster than that can only re-fetch what
// we already have. The tiles keep their own 4s cadence via LivePoller.
// Exported for tests (PlayerManager's PLAYERS_POLL_MS is the same convention):
// a test hardcoding 60_000 would silently drift from this if it ever changes.
export const REFRESH_MS = 60_000;

// Глобально, не на сервер: раскрыл однажды — раскрыто и на других серверах.
const OPEN_KEY = "tt.tickHealth.open";

// The legend that used to sit under the chart as three lines of prose, on
// every load, whether or not any of it applied. Same words, now behind a "?".
//
// N5 (final review): the dot sentence now says WHEN it applies. TickChart
// only draws the thin-minute dot when bucketMinutes === 1 (the 1h and 6h
// windows — 24h/7d aggregate multiple minutes per bucket) — the old wording
// described it unconditionally, so on 24h/7d the legend explained a marker
// the chart never actually shows there.
const LEGEND =
  "A gap means there is no tick rate for that stretch: the server didn't exist yet or was asleep, or a rate couldn't be measured (common right after a start or wake, or at either edge of the window). It isn't a failure. Red band = the core reported it wasn't keeping up. " +
  `On the 1h and 6h windows, where each bucket is a single minute, a faint dashed dot marks one built from fewer than ${THIN_SAMPLES_FLOOR} polls, a weaker reading than the rest of the line.`;

// Why this window shows no p95 line — the SAME two permanent-absence sentences
// the live MSPT tile uses (lib/minecraft.ts), so the two surfaces cannot drift
// on a claim about the same core. Only the "not in this window yet" fallback
// belongs to this component, because it is about the window rather than the core.
function p95AbsenceReason(serverType?: string, serverVersion?: string): string {
  if (neverReportsP95Tail(serverType, serverVersion)) {
    return paperBelowTickQueryFloor(serverType, serverVersion) ? P95_TAIL_ABSENT_BELOW_FLOOR : P95_TAIL_ABSENT_CORE;
  }
  return "No p95 tail reported in this window yet.";
}

type Chip = { label: string; tone: "warn" | "mute" };

// Один рендер чипа на обе поверхности — свёрнутую шапку и .chip-row в теле.
// Это не про стиль: две копии одной разметки расходятся, и тогда одно и то же
// измерение начинает выглядеть по-разному в зависимости от того, раскрыт блок
// или нет. Расхождение здесь — расхождение в claim'е.
function Chips({ chips }: { chips: Chip[] }) {
  return <>{chips.map((c) => <span key={c.label} className="mchip" data-tone={c.tone}>{c.label}</span>)}</>;
}

// Что несёт свёрнутая шапка. Порядок ветвей — не косметика: payload проверяется
// РАНЬШЕ failed, чтобы сорванный фоновый рефреш поверх уже полученного окна
// оставлял на экране чипы, а не заменял их на "couldn't load". И ни одна ветвь
// не имеет права сказать «всё хорошо»: до загрузки — пусто, и после загрузки
// чистого окна — тоже пусто.
//
// Здесь НЕТ положительного чипа, и это тот же запрет, что записан в
// tick-buckets.ts:285 про windowChips: вердикт — не измерение. Прежний
// `no lagging minutes` нарушал его дважды. Во-первых, он врал на пустом окне:
// у сервера, который ставится, стартовал минуту назад или проснулся после сна
// длиннее окна, минутных строк ноль, summarizeWindow отдаёт нули, windowChips
// пуст — и шапка заявляла «лагов не было» про окно, в котором мы не измерили
// ничего (раскрытая карточка в этом же состоянии честно говорит "No tick
// history in this window yet."). Во-вторых, laggingMinutes считает только те
// минуты, где ядро САМО напечатало "lagging": Forge, NeoForge, Pumpkin и
// Paper до 1.20.3 этого слова не печатают никогда, так что их шапки несли бы
// этот чип при любом TPS и навсегда — ровно та ошибка, ради которой рядом
// живёт p95AbsenceReason.
//
// Единственное, что положительная ветвь говорить вправе, — измерение:
// окно провалилось ниже TPS_WARN_FLOOR (строго `<`, см. tick-buckets.ts:210 —
// ровно на пороге чипа не будет), а «lagging» так и не прозвучало.
// Число берётся из того же summary.worst, который раскрытое тело печатает
// строкой worst stretch, так что нового здесь не изобретается ничего.
// Отдельная проверка measuredMinutes не нужна: у пустого окна нет ни чипов,
// ни worst (worstStretch([]) === undefined), и оно само проваливается в
// молчание.
function lowPointChips(payload: TickHistoryPayload, chips: Chip[]): Chip[] {
  if (chips.length > 0) return chips;
  const w = payload.summary.worst;
  // "low", а не "min": рядом стоит `lagging 1 min`, и два разных «min» в одной
  // строке читаются как одна метрика.
  return w ? [{ label: `low ${w.tpsMin.toFixed(1)} TPS`, tone: "warn" }] : [];
}

function CollapsedSummary({ payload, failed, chips }: {
  payload: TickHistoryPayload | null;
  failed: boolean;
  chips: Chip[];
}) {
  if (payload) {
    return (
      <>
        <Chips chips={lowPointChips(payload, chips)} />
        {/* Свёрнутая карточка не поллит, поэтому сорванный фоновый рефреш тут
            уже некому исправить: без этой пометки шапка может сколь угодно
            долго выдавать час назад полученное окно за текущее. Раскрытое тело
            в этом же состоянии печатает "Couldn't refresh. Showing the window
            fetched at …"; шапка обязана сказать то же самое своим регистром. */}
        {failed && <span className="mch-note">couldn&apos;t refresh</span>}
      </>
    );
  }
  if (failed) return <span className="mch-note">couldn&apos;t load</span>;
  return null;
}

export function TickHistoryPanel({ serverId, targetTps, serverType, serverVersion, diagnostics }: {
  serverId: string; targetTps: number; serverType?: string; serverVersion?: string;
  // Auto-snapshot markers for the chart (Task 12) — plain pass-through to
  // TickChart. This panel does not fetch or own this list; DiagnosticsPanel
  // (its own collapsible card, further down the page) does, and page.tsx
  // hands the same server-fetched list to both, so a marker click can name
  // a diagnostic the OTHER card already knows how to show (see TickChart's
  // DIAGNOSTIC_SELECT_EVENT doc comment for why that's a window event and
  // not a prop callback threaded through here).
  diagnostics?: readonly DiagnosticMarker[];
}) {
  const [hours, setHours] = useState(24);
  const [payload, setPayload] = useState<TickHistoryPayload | null>(null);
  const [failed, setFailed] = useState(false);
  const [open, setOpen] = useState(false);

  useEffect(() => {
    // Недоступное хранилище (приватный режим, отключённые куки) не должно
    // ронять панель — она просто перестаёт помнить состояние.
    try { if (localStorage.getItem(OPEN_KEY) === "1") setOpen(true); } catch { /* не помним */ }
  }, []);

  // The single owner of "what request is currently in flight". load() itself
  // creates and installs its own controller here, on EVERY call — the load
  // effect's initial call, the poll effect's immediate call on expand (when
  // the collapsed window has gone stale), the interval's call, and Retry's
  // call all go through this one path, so all four are cancelled the same way
  // instead of the interval and the initial load sharing one controller while
  // Retry has none at all.
  const abortRef = useRef<AbortController | null>(null);

  // Когда мы в последний раз СПРАШИВАЛИ — по часам браузера. Не payload.asOfMs:
  // тот описывает конец окна на стороне сервера, и сравнение его с локальными
  // часами смешивает два разных времени. Отметка ставится в начале запроса, а не
  // по его завершении, чтобы раскрытие поверх летящего запроса не удваивало его.
  const lastLoadAtRef = useRef<number | null>(null);

  const load = useCallback(async (h: number) => {
    lastLoadAtRef.current = Date.now();
    // A brand new ask supersedes whatever the previous one was doing, whether
    // that was the same window's stale poll or a different window entirely —
    // its result would otherwise still be able to land after this call's.
    abortRef.current?.abort();
    const ac = new AbortController();
    abortRef.current = ac;
    try {
      const r = await fetch(`/dashboard/servers/${serverId}/tick-history?hours=${h}`, { signal: ac.signal, cache: "no-store" });
      // The request this call owns may have been superseded (window change,
      // unmount, or a newer retry) while it was in flight. A stubbed fetch in
      // tests (and some real fetch implementations once headers have already
      // arrived) does not itself reject on abort, so this must be checked on
      // the SUCCESS path too, not just in the catch block below — otherwise a
      // cancelled request that still happens to resolve can paint stale data
      // over whatever the newer request already put on screen, or paint
      // anything at all after the component has unmounted.
      if (ac.signal.aborted) return;
      if (!r.ok) { setFailed(true); return; }
      const json = await r.json();
      if (ac.signal.aborted) return;
      setPayload(json);
      setFailed(false);
    } catch {
      // An aborted in-flight request is not a failure — it was cancelled on
      // purpose (window change, unmount, or a newer retry), not by the network.
      if (!ac.signal.aborted) setFailed(true);
    }
  }, [serverId]);

  useEffect(() => {
    // Drop the previous window's data before asking for the new one. Keeping
    // it on screen would put the old window's chart, chips and worst-stretch
    // line under the new window's label — a claim about a stretch of time the
    // data does not come from. The skeleton is the honest state here.
    setPayload(null);
    // Otherwise a background refresh that had just missed left `failed` true
    // across a window change, and the render ternary (failed && !payload)
    // told the user "Couldn't load tick history." about the NEW window's
    // request, which had not even been made yet.
    setFailed(false);
    // Безусловно, в том числе свёрнутым: чипы в свёрнутой шапке — единственное,
    // что видно по умолчанию, и без этого запроса им не на чем стоять.
    load(hours);
    return () => { abortRef.current?.abort(); };
  }, [hours, load]);

  useEffect(() => {
    // Свёрнутый блок не поллит: 1440 запросов в сутки за график, на который
    // никто не смотрит. Этот эффект объявлен ПОСЛЕ загрузочного, поэтому при
    // смене окна тот успевает поставить lastLoadAtRef, и раскрытый блок не
    // делает второй запрос на то же окно.
    if (!open) return;
    const since = lastLoadAtRef.current;
    if (since == null || Date.now() - since >= REFRESH_MS) load(hours);
    const t = setInterval(() => { if (!document.hidden) load(hours); }, REFRESH_MS);
    // Свернуть = погасить интервал. In-flight запрос НЕ абортим: его результат
    // нужен свёрнутой шапке.
    return () => clearInterval(t);
  }, [open, hours, load]);

  const chips = payload ? windowChips(payload.summary) : [];
  const worst = payload?.summary.worst;

  return (
    <div className="mcard" data-open={open} style={{ marginTop: 18 }}>
      <div className="mcard-head">
        {/* Кликабельна тянущаяся левая часть, а не вся шапка: в шапке уже
            живут две кнопки (InfoPopover и .seg-toggle), а вложенные <button>
            — невалидный HTML. */}
        <button
          type="button" className="mch-toggle"
          aria-expanded={open} aria-controls="tick-health-body"
          onClick={() => {
            // next считается из значения в скоупе рендера, а не внутри
            // setOpen(v => …): апдейтер React может вызвать дважды, и побочный
            // эффект в нём записал бы ключ дважды.
            const next = !open;
            setOpen(next);
            try { localStorage.setItem(OPEN_KEY, next ? "1" : "0"); } catch { /* не помним */ }
          }}
        >
          {/* Каретка ПЕРВОЙ, а не последней. Она обязана быть внутри кнопки,
              чтобы по ней кликалось, а всё, что правее кнопки, оказывается
              правее каретки — так «?» уезжал за неё и за переключатель окна,
              хотя по дизайну стоит сразу за заголовком. Решение: двигаем
              каретку влево. */}
          <span className="mch-caret" aria-hidden="true">▸</span>
          Tick health
          {!open && <CollapsedSummary payload={payload} failed={failed} chips={chips} />}
        </button>
        <InfoPopover label="How to read this chart" text={LEGEND} />
        {open && (
          <div className="seg-toggle" role="group" aria-label="History window">
            {WINDOWS.map((w) => (
              <button key={w.hours} type="button" aria-pressed={hours === w.hours} onClick={() => setHours(w.hours)}>
                {w.label}
              </button>
            ))}
          </div>
        )}
      </div>

      {open && (
        <div className="mcard-body" id="tick-health-body">
          {chips.length > 0 && (
            <div className="chip-row"><Chips chips={chips} /></div>
          )}

          {/* The error state replaces the chart ONLY when there is no chart. A
              failed background refresh over an already-drawn window keeps the
              chart and says the data is stale (below) — throwing away a good
              reading because the next poll missed is not more honest, it is just
              less useful. */}
          {failed && !payload ? (
            // No payload yet means we don't know whether THIS server's core
            // reports a p95 tail — chartHeight(true) assumes the common case
            // (most cores do) rather than the old flat 220, which matched
            // NEITHER real shape (266 with p95, 178 without) and made the layout
            // shift no matter which one the real chart turned out to be.
            <div className="mchart-skeleton" style={{ minHeight: chartHeight(true), gap: 10, gridAutoFlow: "row" }}>
              <p className="mono" style={{ color: "var(--text-mute)", fontSize: 13 }}>Couldn&apos;t load tick history.</p>
              <button type="button" className="btn" onClick={() => { setFailed(false); load(hours); }}>Retry</button>
            </div>
          ) : !payload ? (
            <div className="mchart-skeleton" style={{ minHeight: chartHeight(true) }}>
              <p className="mono" style={{ color: "var(--text-mute)", fontSize: 13 }}>Loading tick history…</p>
            </div>
          ) : payload.buckets.length === 0 ? (
            // Here we DO have a real payload, so the exact height is known —
            // no need to guess.
            <div className="mchart-skeleton" style={{ minHeight: chartHeight(payload.hasP95) }}>
              <p className="mono" style={{ color: "var(--text-mute)", fontSize: 13 }}>No tick history in this window yet.</p>
            </div>
          ) : (
            <>
              {failed && (
                <p className="mono" style={{ fontSize: 11, color: "var(--warn)", marginTop: 4 }}>
                  Couldn&apos;t refresh. Showing the window fetched at {hhmm(payload.asOfMs)} UTC.
                </p>
              )}
              <TickChart payload={payload} targetTps={targetTps} diagnostics={diagnostics} />
              {/* An absent panel still owes a reason — the same rule the tiles
                  follow. Without this the p95 row just silently isn't there. */}
              {!payload.hasP95 && (
                <p className="mono" style={{ fontSize: 11, color: "var(--text-mute)", marginTop: 4 }}>
                  {p95AbsenceReason(serverType, serverVersion)}
                </p>
              )}
              {worst && (
                <p className="mono" style={{ fontSize: 11.5, color: "var(--text-dim)", marginTop: 6 }}>
                  {worstStretchText(worst, targetTps)}
                </p>
              )}
            </>
          )}
        </div>
      )}
    </div>
  );
}
