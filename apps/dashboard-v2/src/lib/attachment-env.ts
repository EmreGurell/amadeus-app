import { createContext, useContext } from "react";

// The environment ("local", or a server id) whose attachments the transcript on
// screen refers to. An attachment id means a file on one machine, so reading it
// (preview, open, status) has to ask that machine.
export const AttachmentEnvContext = createContext("local");
export const useAttachmentEnv = (): string => useContext(AttachmentEnvContext);
