// Loaded only by the feature-gated native dev bootstrap; never imported by product code.
import type { mountBrowserSpike } from "./browser-spike";
export type ProbeResults = Record<string, boolean | number>;
type Spike = Awaited<ReturnType<typeof mountBrowserSpike>>;
export type ProbeDependencies = {
  url: string; mount: () => Promise<Spike>;
  sleep: (ms: number) => Promise<void>;
  wait: (predicate: () => boolean | Promise<boolean>) => Promise<boolean>;
  checkpoint: (name: string) => Promise<void>;
  commands: () => Promise<ProbeResults>;
  downloads: () => Promise<number>;
  dropdown: (open: boolean) => Promise<boolean>;
  resize: (checkpoint: () => Promise<void>) => Promise<ProbeResults>;
  write: (results: ProbeResults) => Promise<void>;
};

export async function runBrowserProbe(d: ProbeDependencies): Promise<ProbeResults> {
  const r: ProbeResults = { completed: false, failureStep: 0 };
  let spike: Spike | undefined;
  let stage = 0;
  const checkpoint = async (name: string) => { await d.checkpoint(name); await d.sleep(4000); };
  const next = new URL("/next", d.url).href;
  const page = d.url;
  try {
    stage = 1; spike = await d.mount();
    const s = spike;
    r.loaded = await d.wait(() => s.loaded());
    const status = await s.status();
    r.createdCount = status.count; r.legacyMainAvailable = status.legacyMainAvailable;
    Object.assign(r, await d.commands());
    r.childVisible = await d.wait(async () => (await s.snapshot()).hidden === false);
    await checkpoint("child-visible");
    stage = 2;
    r.fixtureReported = await d.wait(() => s.fixtureReport()?.ready === true);
    const report = s.fixtureReport();
    r.fixtureBridgePresent = report?.bridgePresent === true;
    r.fixtureAppInvokeDenied = report?.appInvokeAllowed === false;
    r.fixtureEventInvokeDenied = report?.eventInvokeAllowed === false;
    const settled = (expected: string, version: number) => d.wait(async () => s.loaded(expected) && s.loadVersion() > version && await s.urlIs(expected));
    stage = 3; const beforeLink = s.loadVersion(); await s.fixture("link");
    r.linkUrlIs = await settled(next, beforeLink);
    const beforeBack = s.loadVersion(); await s.back(); r.backUrlIs = await settled(page, beforeBack);
    r.backAddressIs = await d.wait(() => s.addressIs(page));
    const beforeForward = s.loadVersion(); await s.forward(); r.forwardUrlIs = await settled(next, beforeForward);
    const beforeReload = s.loadVersion(); await s.reload();
    r.reloadUrlIs = await d.wait(async () => s.loaded(next) && s.loadVersion() > beforeReload && await s.urlIs(next));
    r.reloadAddressIs = await d.wait(() => s.addressIs(next));
    stage = 4; const beforeNavigate = s.loadVersion(); await s.navigate(page); await settled(page, beforeNavigate);
    const beforeRedirect = s.loadVersion(); await s.fixture("redirect"); r.redirectUrlIs = await settled(next, beforeRedirect);
    await d.wait(() => s.loaded());
    await s.fixture("spa");
    r.spaUrlIs = await d.wait(() => s.urlIs(new URL("/spa", page).href));
    r.spaTitleIs = await d.wait(() => s.titleIs("SPA title"));
    r.spaAddressIs = await d.wait(() => s.addressIs(new URL("/spa", page).href));
    stage = 5;
    const countBefore = (await s.status()).count;
    await s.fixture("popup"); await d.sleep(1000);
    r.popupCountUnchanged = (await s.status()).count === countBefore;
    const downloadsBefore = await d.downloads();
    await s.fixture("download"); await d.sleep(2000);
    r.downloadListingReadable = downloadsBefore >= 0;
    r.downloadCountUnchanged = downloadsBefore >= 0 && await d.downloads() === downloadsBefore;
    for (const scheme of ["file", "tauri", "custom"] as const) {
      await s.fixture(scheme); await d.sleep(750);
      r[`${scheme}UrlUnchanged`] = await s.urlIs(new URL("/spa", page).href);
    }
    stage = 6; await s.add(2); await s.activate(2);
    await d.wait(() => s.loaded());
    r.twoTabsCount = (await s.status()).count;
    await checkpoint("two-tabs");
    await s.activate(1); await s.close(2);
    r.closedSecondCount = (await s.status()).count;
    stage = 7; await s.overlay(true);
    r.overlayHidden = await d.wait(async () => (await s.snapshot()).hidden === true);
    r.dropdownOpened = await d.dropdown(true);
    await checkpoint("overlay-on");
    await s.overlay(false);
    r.overlayNestedHidden = (await s.snapshot()).hidden === true;
    r.dropdownClosed = await d.dropdown(false);
    r.overlayRestored = await d.wait(async () => (await s.snapshot()).hidden === false);
    stage = 8;
    // The product command returns before popup tracking, and its close event
    // confirms the native tracking loop has ended before resize/storage steps.
    await s.menu(); r.nativeMenuCommandReturned = true;
    r.nativeMenuCompleted = await d.wait(() => s.menuClosed());
    if (!r.nativeMenuCompleted) throw new Error("Native tracking did not finish");
    stage = 9; Object.assign(r, await d.resize(() => checkpoint("after-resize")));
    stage = 10; await s.fixture("storage-set");
    r.storageSet = await d.wait(() => s.fixtureReport()?.storagePresent === true && s.fixtureReport()?.cookiePresent === true);
    const storageReload = s.loadVersion(); await s.reload();
    r.storageSurvivesReload = await d.wait(() => s.loadVersion() > storageReload && s.fixtureReport()?.storagePresent === true && s.fixtureReport()?.cookiePresent === true);
    await s.close(1); const beforeRecreate = s.loadVersion();
    await s.add(1, page); await s.activate(1);
    r.storageGoneAfterRecreate = await d.wait(() => s.loaded() && s.loadVersion() > beforeRecreate && s.fixtureReport()?.ready === true && s.fixtureReport()?.storagePresent === false && s.fixtureReport()?.cookiePresent === false);
    const final = await s.status();
    r.layoutRoundTripP95Ms = final.layoutRoundTripP95Ms ?? 0;
    r.layoutSamplesPresent = final.layoutRoundTripP95Ms !== null;
    r.layoutError = final.lastError;
    r.completed = true;
  } catch { r.failureStep = stage; }
  finally {
    try { await d.dropdown(false); } catch { r.dropdownCleanupFailed = true; }
    try {
      await spike?.dispose();
      if (spike) {
        const final = await spike.status();
        r.disposedCount = final.count; r.disposedLegacyMainAvailable = final.legacyMainAvailable;
      }
      r.commandsAfterDispose = Object.values(await d.commands()).every(value => value === true);
      await checkpoint("disposed");
    } catch { r.cleanupFailed = true; r.completed = false; }
    await d.write(r);
  }
  return r;
}
