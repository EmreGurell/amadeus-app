export interface EditorLeaveApprovalToken {
  current: boolean;
}

export function runAfterDirtyEditorApproval(
  dirty: boolean,
  confirmDiscard: () => boolean | Promise<boolean>,
  action: () => void,
  approvalToken?: EditorLeaveApprovalToken,
): boolean | Promise<boolean> {
  const preapproved = approvalToken?.current ?? false;
  if (approvalToken) approvalToken.current = false;
  if (!dirty || preapproved) {
    action();
    return true;
  }

  const approval = confirmDiscard();
  if (typeof approval === "boolean") {
    if (!approval) return false;
    action();
    return true;
  }

  return approval.then((accepted) => {
    if (!accepted) return false;
    action();
    return true;
  });
}
