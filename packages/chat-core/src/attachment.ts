export type AttachmentKind = "image" | "pdf" | "text";
// Audio and video only come from the model (SendFileToUser); a person cannot attach them.
export type StoredAttachmentKind = AttachmentKind | "audio" | "video";
export interface AttachmentMetadata {
  id: string;
  name: string;
  kind: StoredAttachmentKind;
  mime: string;
  size: number;
}
