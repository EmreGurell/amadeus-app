export function ChatSkillRemovalNotice({ message }: { message: string | null }) {
  return message ? <p role="status" className="mx-4 mt-2 text-xs text-error">{message}</p> : null;
}
