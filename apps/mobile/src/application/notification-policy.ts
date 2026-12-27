export interface LocalNotification { title: string; body: string }

// What a chat running behind the screen tells the person. The text is fixed: a lock screen shows it, and nothing
// about the chat may go in. That includes its title, which is cut from the first message and can carry a command,
// a path or a secret.
export function notificationFor(event: { type: string; terminal?: unknown; kind?: unknown }): LocalNotification | null {
  switch (event.type) {
    // A question the model asks (AskUserQuestion, H2.9b) rides the same event; its text is fixed too.
    // A plugin install request (RequestPluginInstall, H8.2-4) too: never its address or its reason.
    case 'approval_request': return event.kind === 'question'
      ? { title: 'Soru var', body: 'Bir sohbette model cevabını bekliyor' }
      : event.kind === 'plugin_install'
        ? { title: 'Onay bekliyor', body: 'Bir sohbette bir eklenti isteği seni bekliyor' }
        : { title: 'İzin gerekiyor', body: 'Bir sohbette bir araç onayını bekliyor' };
    // The model's notice to the person (NotifyUser, H7.3a): its own words are in the chat, never here.
    case 'user_notice': return { title: 'Haber var', body: 'Bir iş sana haber verdi' };
    // Files it handed over (SendFileToUser, H7.3c): neither their names nor the caption.
    case 'user_file': return { title: 'Haber var', body: 'Bir dosya gönderildi' };
    // A page it shows (Artifact, H7.3d): not its title.
    case 'user_artifact': return { title: 'Haber var', body: 'Bir sayfa hazırlandı' };
    case 'done': return { title: 'Yanıt hazır', body: 'Bir sohbette yanıt tamamlandı' };
    case 'error': return event.terminal === true ? { title: 'Sohbet durdu', body: 'Bir sohbet yanıt vermeyi bıraktı' } : null;
    default: return null;
  }
}

// The chat a tap opens. The system stores a notification's data with it, so it follows the same rule as the text: the
// chat's id and nothing else; the screen reads the title from the chat's record.
export function notificationHref(sessionId: number): string {
  return `/sohbet/${sessionId}`;
}
