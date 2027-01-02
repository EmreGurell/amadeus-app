// Raised by a repository when the backend rejects a guarded write because the
// stored transcript changed since it was read (HTTP 409). The caller re-reads and retries.
export class TranscriptConflictError extends Error {
  constructor(message = 'Sohbet başka bir istemcide değişti') {
    super(message);
    this.name = 'TranscriptConflictError';
  }
}

// Raised when the other side does not let a phone do this (HTTP 403): an Amadeus from before the phone could.
export class NotAllowedError extends Error {
  constructor(message = 'Karşı taraftaki Amadeus eski sürüm, güncellenince bu telefondan da yapılabilir') {
    super(message);
    this.name = 'NotAllowedError';
  }
}

// Raised when an approval can no longer be answered (HTTP 404): it was answered elsewhere, or the call waiting on it went away.
export class ApprovalGoneError extends Error {
  constructor(message = 'İzin artık beklemiyor') {
    super(message);
    this.name = 'ApprovalGoneError';
  }
}
