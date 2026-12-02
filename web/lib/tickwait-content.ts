// Static content behind /tickwait (ADR-0105): where to get the plugin, and the
// calibration runs measured on our DEV box. Both are JSON files so the page has
// no hand-typed numbers or links — test/tickwait.test.ts checks them.
import release from "@/content/tickwait/release.json";
import calibration from "@/content/tickwait/calibration.json";

export type TickWaitRelease = {
  version: string;
  /** Empty until published — the page then says so instead of linking nowhere. */
  downloadUrl: string; modrinthUrl: string; hangarUrl: string; sourceUrl: string;
};
export const tickwaitRelease: TickWaitRelease = release;

export type KernelRun = { label: string; runtimeMs: number; waitMs: number; throttledMs: number };
export type PaperRun = {
  label: string;
  waitPerSecondMs: number; waitShare: number;
  capShare: number; selfShare: number; outsideShare: number;
  tickMs: number; tickWorkMs: number; tickWaitMs: number; tps: number;
};
export type Calibration = {
  capturedAt: string;
  machine: string;
  kernel: { windowMs: number; what: string; runs: KernelRun[] };
  /** What TickWait itself costs, measured on the same box. */
  overhead: { readUs: number; readsPerTick: number; samplerMsPerSecond: number; how: string };
  paper: { what: string; runs: PaperRun[] };
  /** Server builds TickWait was run on, with what worked there. */
  testedOn: string[];
};
export const tickwaitCalibration: Calibration = calibration;
