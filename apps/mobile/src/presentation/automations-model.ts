import type { Automation, AutomationRun, AutomationTrigger } from '../domain/automations.ts';

// The words of the desktop's automation-format.ts, for a narrow screen.
const DAYS: Record<string, string> = { mon: 'Pzt', tue: 'Sal', wed: 'Çar', thu: 'Per', fri: 'Cum', sat: 'Cmt', sun: 'Paz' };
const MONTHS = ['Oca', 'Şub', 'Mar', 'Nis', 'May', 'Haz', 'Tem', 'Ağu', 'Eyl', 'Eki', 'Kas', 'Ara'];
const REASONS: Record<string, string> = {
  disabled: 'Otomasyon kapalıydı',
  chain_depth_limit: 'Otomasyon zinciri sınırına ulaştı',
  routine_source_permission_changed: 'Kaynak izni değişti',
  routine_delivery_permission_changed: 'Teslimat izni değişti',
  routine_agent_required: 'Bot seçilmemiş',
  routine_agent_unavailable: 'Bot bulunamadı ya da kapalı',
  target_agent_missing: 'Bot bulunamadı',
  target_agent_disabled: 'Bot kapalı',
  open_work_unavailable: 'Açık işler okunamadı',
  no_agent_for_brand: 'Bu marka için bot yok',
  scheduler_error: 'Zamanlayıcı hatası',
  expired: 'Süresi doldu',
  agent_rate_limited: 'Saatlik çalışma sınırı doldu',
  missed_tolerance: 'O saatte bilgisayar ya da uygulama kapalıydı',
};

const two = (n: number): string => String(n).padStart(2, '0');

/** "Bugün 08:00", "Dün 08:00", "Yarın 08:00", else "30 Ara 08:00"; in the phone's own time. */
export function dayAndTime(value: string | null, now: number): string {
  const date = new Date(value ?? Number.NaN);
  if (Number.isNaN(date.getTime())) return '—';
  const today = new Date(now);
  const dayOf = (d: Date): number => Date.UTC(d.getFullYear(), d.getMonth(), d.getDate()) / 86_400_000;
  const near = new Map([[-1, 'Dün'], [0, 'Bugün'], [1, 'Yarın']]).get(dayOf(date) - dayOf(today));
  const year = date.getFullYear() === today.getFullYear() ? '' : ` ${date.getFullYear()}`;
  return `${near ?? `${date.getDate()} ${MONTHS[date.getMonth()]}${year}`} ${two(date.getHours())}:${two(date.getMinutes())}`;
}

export function triggerText(trigger: AutomationTrigger, now: number): string {
  switch (trigger.type) {
    case 'interval': return trigger.everyMinutes % 60 === 0 ? `Her ${trigger.everyMinutes / 60} saatte` : `Her ${trigger.everyMinutes} dakikada`;
    case 'daily': return `Her gün ${trigger.at}`;
    case 'weekly': return `${trigger.days.map((day) => DAYS[day] ?? day).join(', ')} ${trigger.at}`;
    case 'once': return `Tek sefer · ${dayAndTime(trigger.at, now)}`;
    case 'status': return 'Okunmamış e-posta gelince';
    case 'event': return trigger.name === 'email.received' ? 'Yeni posta gelince' : `Olay: ${trigger.name}`;
  }
}

/** The line under an automation's name in the list. */
export function automationLine(automation: Automation, now: number): string {
  if (automation.expired) return 'Süresi doldu';
  return `${triggerText(automation.trigger, now)}${automation.enabled ? '' : ' · Kapalı'}`;
}

/** When it runs next, or null when nothing is planned. */
export function nextRunText(automation: Automation, now: number): string | null {
  return automation.enabled && !automation.expired && automation.nextRunAt ? dayAndTime(automation.nextRunAt, now) : null;
}

const deliveries = (run: AutomationRun): Array<{ type?: unknown; status?: unknown }> =>
  (Array.isArray(run.detail?.delivery) ? run.detail.delivery : []).filter((item) => typeof item === 'object' && item !== null);

function reasonOf(run: AutomationRun): string {
  if (typeof run.detail?.error === 'string') return run.detail.error;
  const reason = run.detail?.reason;
  if (typeof reason === 'string') return REASONS[reason] ?? reason;
  return run.taskError ?? '';
}

/** How a run went, in the desktop's order of questions (automation-run-classifier.ts). */
export function runResult(run: AutomationRun): { text: string; failed: boolean; going: boolean } {
  const is = (text: string, more: { failed?: boolean; going?: boolean } = {}) => ({ text, failed: false, going: false, ...more });
  const why = (label: string) => { const reason = reasonOf(run); return reason ? `${label} · ${reason}` : label; };
  if (run.taskError?.startsWith('cancelled:')) return is('İptal edildi');
  if (run.taskStatus === 'pending') return is('Sırada', { going: true });
  if (run.taskStatus === 'running') return is('Çalışıyor', { going: true });
  if (run.outcome === 'error' || run.taskStatus === 'error') return is(why('Hata'), { failed: true });
  const sent = deliveries(run);
  if (sent.some((item) => item.status === 'failed' || item.status === 'blocked_adapter_unavailable')) return is(why('Sonuç iletilemedi'), { failed: true });
  if (sent.some((item) => item.type === 'connector' && item.status === 'pending_result')) return is('Teslim bekleniyor', { going: true });
  if (run.taskStatus === 'done') return is(sent.some((item) => item.status === 'silent') ? 'Tamamlandı · yeni bir şey yok' : 'Tamamlandı');
  if (run.taskStatus === 'paused') return is(run.taskError?.startsWith('verification_pending') ? 'İnceleme bekliyor' : 'Duraklatıldı');
  if (run.outcome === 'skipped') return is(why('Atlandı'));
  return is('Başladı', { going: true });
}
