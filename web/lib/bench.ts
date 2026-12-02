import run from "@/content/bench/cpu-oversell.json";

// Результат MSPT-стенда: один прогон, снятый harness'ом video/bench и
// скопированный сюда scripts/gen-bench-data.mjs. Ни одно число из него не
// перенабирается в разметке — страница читает эти поля.

export type BenchSample = { t: number; mspt: number; tps: number };
export type BenchSeries = { server: string; samples: BenchSample[] };
export type BenchStats = { msptAvg: number; msptP50: number; msptP95: number; tpsAvg: number };
export type BenchArm = {
  id: string;
  servers: number;
  cpusPerServer: number;
  series: BenchSeries[];
  stats: BenchStats;
};
export type BenchRun = {
  manifest: {
    capturedAt: string;
    box: { host: string; cpuModel: string; cores: number; kernel: string };
    image: string;
    mcVersion: string;
    serverType: string;
    seed: string;
    heapMb: number;
    cpuset: string;
    warmupSec: number;
    sampleIntervalSec: number;
    durationSec: number;
    load: {
      kind: string;
      mob: string;
      count: number;
      radius: number;
      persistent: boolean;
      invulnerable: boolean;
      world: {
        timeSet: string;
        doDaylightCycle: boolean;
        doMobSpawning: boolean;
        randomTickSpeed: number;
        maxEntityCramming: number;
        forceload: number[];
      };
    };
    entityCounts: Record<string, Record<string, { afterSeed: number; afterWarmup: number; afterSampling: number }>>;
  };
  arms: BenchArm[];
};

export const benchRun = run as unknown as BenchRun;

export function arm(id: string): BenchArm {
  const found = benchRun.arms.find(a => a.id === id);
  // Пустая плитка вместо числа читается как «померили ноль». Лучше упасть на
  // сборке, чем показать несуществующий замер.
  if (!found) throw new Error(`unknown arm "${id}" in bench result`);
  return found;
}

/**
 * Во сколько раз дороже обошёлся тик, когда тот же поток делили три сервера.
 * Считается из данных: захардкоженное число пережило бы перезамер и стало бы
 * ложью ровно в тот момент, когда обновят result.json.
 */
export function oversellRatio(): number {
  return arm("oversubscribed").stats.msptAvg / arm("dedicated").stats.msptAvg;
}

export function armLabel(a: BenchArm): string {
  return a.servers === 1
    ? "1 server on the pinned thread"
    : `${a.servers} servers on the same thread`;
}

/** Доля 50-мс бюджета тика, которую съел средний тик арма. */
export function tickBudgetPct(a: BenchArm): number {
  return (a.stats.msptAvg / 50) * 100;
}
