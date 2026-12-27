//! Pure state machine. No filesystem, credentials, network, or Tauri dependency.
//! Window labels come from the calling Webview, never from caller JSON.
use std::collections::{HashMap, HashSet};

pub const MAIN: &str = "main";
pub const TRANSFER_TIMEOUT_MS: u64 = 15_000;
pub const MAX_SEED_BYTES: usize = 512 * 1024;
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Error {
    Forbidden,
    UnknownScope,
    StaleEpoch,
    Frozen,
    Busy,
    Invalid,
    Expired,
    AlreadyClaimed,
}
type Result<T> = std::result::Result<T, Error>;
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum Action {
    Focus(String),
    Queued,
    FreezeSnapshot {
        scope: String,
        epoch: u64,
    },
    OpenChild {
        label: String,
    },
    Committed {
        source: String,
        child: String,
        scope: String,
        transfer_id: String,
        epoch: u64,
    },
    RolledBack,
    HideUntilIdle,
    CloseSnapshot {
        scope: String,
        epoch: u64,
    },
    ReturnedToMain {
        scope: String,
        epoch: u64,
    },
}
#[derive(Debug)]
enum Phase {
    Owned,
    Queued,
    FreezePending,
    Transfer {
        child: String,
        transfer_id: String,
        token: String,
        seed: Option<String>,
        claimed: bool,
        expires: u64,
    },
    Closing,
}
#[derive(Debug)]
struct Scope {
    owner: String,
    epoch: u64,
    activity: HashSet<String>,
    phase: Phase,
    close_pending: bool,
    returned_seed: Option<String>,
}
#[derive(Default, Debug)]
pub struct Registry {
    scopes: HashMap<String, Scope>,
    children: HashMap<String, String>,
    next_epoch: u64,
    aliases: HashMap<String, String>,
}
impl Registry {
    fn epoch(&mut self) -> u64 {
        self.next_epoch += 1;
        self.next_epoch
    }
    fn owned(&mut self, caller: &str, key: &str, epoch: u64) -> Result<&mut Scope> {
        let scope = self.scopes.get_mut(key).ok_or(Error::UnknownScope)?;
        if scope.owner != caller {
            return Err(Error::Forbidden);
        }
        if scope.epoch != epoch {
            return Err(Error::StaleEpoch);
        }
        Ok(scope)
    }
    pub fn register(&mut self, caller: &str, key: &str) -> Result<Action> {
        if caller != MAIN || key.is_empty() || key.len() > 160 {
            return Err(Error::Forbidden);
        }
        if let Some(scope) = self.scopes.get(key) {
            return Ok(Action::Focus(scope.owner.clone()));
        }
        let epoch = self.epoch();
        self.scopes.insert(
            key.into(),
            Scope {
                owner: MAIN.into(),
                epoch,
                activity: HashSet::new(),
                phase: Phase::Owned,
                close_pending: false,
                returned_seed: None,
            },
        );
        Ok(Action::Focus(MAIN.into()))
    }
    pub fn promote(&mut self, caller: &str, from: &str, to: &str, epoch: u64) -> Result<()> {
        if !from.starts_with("draft:") || !to.starts_with("session:") || to.len() > 160 {
            return Err(Error::Invalid);
        }
        self.owned(caller, from, epoch)?;
        if let Some(existing) = self.scopes.get(to) {
            if existing.owner != caller
                || !existing.activity.is_empty()
                || !matches!(existing.phase, Phase::Owned)
            {
                return Err(Error::Busy);
            }
        }
        let scope = self.scopes.remove(from).unwrap();
        if caller != MAIN {
            self.children.insert(caller.into(), to.into());
        }
        self.scopes.insert(to.into(), scope);
        self.aliases.insert(from.into(), to.into());
        Ok(())
    }
    pub fn reset(&mut self) -> Vec<String> {
        let children = self.children.keys().cloned().collect();
        self.scopes.clear();
        self.children.clear();
        self.aliases.clear();
        self.next_epoch += 1;
        children
    }
    pub fn pending_child(&self, key: &str) -> Option<String> {
        self.scopes.get(key).and_then(|s| match &s.phase {
            Phase::Transfer { child, .. } => Some(child.clone()),
            _ => None,
        })
    }
    pub fn has_children(&self) -> bool {
        !self.children.is_empty()
    }
    pub fn returned_scopes(&self) -> Vec<(String, u64)> {
        self.scopes
            .iter()
            .filter_map(|(key, s)| s.returned_seed.as_ref().map(|_| (key.clone(), s.epoch)))
            .collect()
    }
    pub fn child_scope(&self, label: &str) -> Option<(&str, u64)> {
        self.children
            .get(label)
            .and_then(|key| self.scopes.get(key).map(|s| (key.as_str(), s.epoch)))
    }
    pub fn owner(&self, key: &str) -> Option<(&str, u64)> {
        self.scopes
            .get(key)
            .map(|scope| (scope.owner.as_str(), scope.epoch))
    }
    // Acquire once before preflight. Hold through stream, queue advancement and final persistence.
    pub fn begin_activity(&mut self, caller: &str, key: &str, epoch: u64, id: &str) -> Result<()> {
        if id.is_empty() || id.len() > 128 {
            return Err(Error::Invalid);
        }
        let scope = self.owned(caller, key, epoch)?;
        if !matches!(scope.phase, Phase::Owned)
            || scope.close_pending
            || scope.returned_seed.is_some()
        {
            return Err(Error::Frozen);
        }
        if !scope.activity.insert(id.into()) {
            return Err(Error::Invalid);
        }
        Ok(())
    }
    pub fn continue_activity(
        &mut self,
        caller: &str,
        key: &str,
        epoch: u64,
        id: &str,
        parent: &str,
    ) -> Result<()> {
        if id.is_empty() || id.len() > 128 {
            return Err(Error::Invalid);
        }
        let scope = self.owned(caller, key, epoch)?;
        if !matches!(scope.phase, Phase::Owned | Phase::Queued)
            || !scope.activity.contains(parent)
            || !parent.starts_with("view-queue-")
        {
            return Err(Error::Frozen);
        }
        if !scope.activity.insert(id.into()) {
            return Err(Error::Invalid);
        }
        Ok(())
    }
    pub fn end_activity(
        &mut self,
        caller: &str,
        key: &str,
        epoch: u64,
        id: &str,
    ) -> Result<Option<Action>> {
        let current = self.aliases.get(key).cloned().unwrap_or_else(|| key.into());
        let key = current.as_str();
        let scope = self.owned(caller, key, epoch)?;
        if !scope.activity.remove(id) {
            return Err(Error::Invalid);
        }
        if !scope.activity.is_empty() {
            return Ok(None);
        }
        if scope.close_pending {
            scope.phase = Phase::Closing;
            return Ok(Some(Action::CloseSnapshot {
                scope: key.into(),
                epoch,
            }));
        }
        if matches!(scope.phase, Phase::Queued) {
            scope.phase = Phase::FreezePending;
            return Ok(Some(Action::FreezeSnapshot {
                scope: key.into(),
                epoch,
            }));
        }
        Ok(None)
    }
    pub fn request_detach(&mut self, caller: &str, key: &str) -> Result<Action> {
        if caller != MAIN {
            return Err(Error::Forbidden);
        }
        let scope = self.scopes.get_mut(key).ok_or(Error::UnknownScope)?;
        if scope.owner != MAIN {
            return Ok(Action::Focus(scope.owner.clone()));
        }
        if let Phase::Transfer { child, .. } = &scope.phase {
            return Ok(Action::Focus(child.clone()));
        }
        if !scope.activity.is_empty() {
            scope.phase = Phase::Queued;
            return Ok(Action::Queued);
        }
        scope.phase = Phase::FreezePending;
        Ok(Action::FreezeSnapshot {
            scope: key.into(),
            epoch: scope.epoch,
        })
    }
    // Seed is validated/serialized by a strict DTO in the Tauri adapter, never arbitrary IPC JSON.
    // Token and label are generated by Rust with OS randomness, not supplied by JavaScript.
    pub fn prepare(
        &mut self,
        caller: &str,
        key: &str,
        epoch: u64,
        transfer_id: &str,
        child: &str,
        token: &str,
        seed: String,
        now: u64,
    ) -> Result<Action> {
        if transfer_id.is_empty()
            || transfer_id.len() > 128
            || caller != MAIN
            || !child.starts_with("chat-")
            || child.len() > 80
            || token.len() < 32
            || seed.len() > MAX_SEED_BYTES
            || self.children.contains_key(child)
        {
            return Err(Error::Invalid);
        }
        let scope = self.owned(caller, key, epoch)?;
        if !scope.activity.is_empty() {
            return Err(Error::Busy);
        }
        if !matches!(scope.phase, Phase::FreezePending) {
            return Err(Error::Frozen);
        }
        scope.phase = Phase::Transfer {
            child: child.into(),
            transfer_id: transfer_id.into(),
            token: token.into(),
            seed: Some(seed),
            claimed: false,
            expires: now.saturating_add(TRANSFER_TIMEOUT_MS),
        };
        self.children.insert(child.into(), key.into());
        Ok(Action::OpenChild {
            label: child.into(),
        })
    }
    pub fn claim_seed(&mut self, caller: &str, token: &str, now: u64) -> Result<String> {
        let key = self.children.get(caller).ok_or(Error::Forbidden)?;
        let scope = self.scopes.get_mut(key).ok_or(Error::UnknownScope)?;
        let Phase::Transfer {
            child,
            token: expected,
            seed,
            claimed,
            expires,
            ..
        } = &mut scope.phase
        else {
            return Err(Error::Forbidden);
        };
        if child != caller || token != expected {
            return Err(Error::Forbidden);
        }
        if now >= *expires {
            return Err(Error::Expired);
        }
        let value = seed.take().ok_or(Error::AlreadyClaimed)?;
        *claimed = true;
        Ok(value)
    }
    pub fn child_ready(&mut self, caller: &str, epoch: u64, now: u64) -> Result<Action> {
        let key = self.children.get(caller).ok_or(Error::Forbidden)?.clone();
        let scope = self.scopes.get(&key).ok_or(Error::UnknownScope)?;
        if scope.epoch != epoch {
            return Err(Error::StaleEpoch);
        }
        let Phase::Transfer {
            child,
            transfer_id,
            claimed,
            expires,
            ..
        } = &scope.phase
        else {
            return Err(Error::Forbidden);
        };
        if child != caller || !claimed {
            return Err(Error::Forbidden);
        }
        if now >= *expires {
            return Err(Error::Expired);
        }
        let transfer_id = transfer_id.clone();
        let epoch = self.epoch();
        let scope = self.scopes.get_mut(&key).unwrap();
        let source = std::mem::replace(&mut scope.owner, caller.into());
        scope.epoch = epoch;
        scope.phase = Phase::Owned;
        Ok(Action::Committed {
            source,
            child: caller.into(),
            scope: key,
            transfer_id,
            epoch,
        })
    }
    pub fn rollback(&mut self, caller: &str, key: &str, epoch: u64) -> Result<Action> {
        if caller != MAIN {
            return Err(Error::Forbidden);
        }
        let scope = self.owned(caller, key, epoch)?;
        let child = match &scope.phase {
            Phase::Transfer { child, .. } => Some(child.clone()),
            Phase::Queued | Phase::FreezePending | Phase::Owned => None,
            _ => return Err(Error::Invalid),
        };
        scope.phase = Phase::Owned;
        if let Some(child) = child {
            self.children.remove(&child);
        }
        Ok(Action::RolledBack)
    }
    pub fn expire(&mut self, now: u64) -> Vec<(String, String)> {
        let expired: Vec<_> = self
            .scopes
            .iter()
            .filter_map(|(key, scope)| match &scope.phase {
                Phase::Transfer { child, expires, .. } if now >= *expires => {
                    Some((key.clone(), child.clone(), scope.epoch))
                }
                _ => None,
            })
            .collect();
        expired
            .into_iter()
            .filter_map(|(key, child, epoch)| {
                self.rollback(MAIN, &key, epoch).ok().map(|_| (key, child))
            })
            .collect()
    }
    pub fn request_close(&mut self, caller: &str, epoch: u64) -> Result<Action> {
        let key = self.children.get(caller).ok_or(Error::Forbidden)?.clone();
        let scope = self.owned(caller, &key, epoch)?;
        scope.close_pending = true;
        if !scope.activity.is_empty() {
            return Ok(Action::HideUntilIdle);
        }
        scope.phase = Phase::Closing;
        Ok(Action::CloseSnapshot { scope: key, epoch })
    }
    // Hidden child stays alive until it supplied this snapshot. Main can claim it later if main was closed.
    pub fn cancel_close(&mut self, caller: &str, epoch: u64) -> Result<()> {
        let key = self.children.get(caller).ok_or(Error::Forbidden)?.clone();
        let scope = self.owned(caller, &key, epoch)?;
        if !scope.close_pending {
            return Err(Error::Invalid);
        }
        scope.close_pending = false;
        scope.phase = Phase::Owned;
        Ok(())
    }
    pub fn commit_close(&mut self, caller: &str, epoch: u64, seed: String) -> Result<Action> {
        if seed.len() > MAX_SEED_BYTES {
            return Err(Error::Invalid);
        }
        let key = self.children.get(caller).ok_or(Error::Forbidden)?.clone();
        let scope = self.owned(caller, &key, epoch)?;
        if !matches!(scope.phase, Phase::Closing) || !scope.activity.is_empty() {
            return Err(Error::Busy);
        }
        let epoch = self.epoch();
        let scope = self.scopes.get_mut(&key).unwrap();
        scope.owner = MAIN.into();
        scope.epoch = epoch;
        scope.phase = Phase::Owned;
        scope.close_pending = false;
        scope.returned_seed = Some(seed);
        self.children.remove(caller);
        Ok(Action::ReturnedToMain { scope: key, epoch })
    }
    pub fn claim_returned(
        &mut self,
        caller: &str,
        key: &str,
        epoch: u64,
    ) -> Result<Option<String>> {
        if caller != MAIN {
            return Err(Error::Forbidden);
        }
        Ok(self.owned(caller, key, epoch)?.returned_seed.clone())
    }
    pub fn acknowledge_returned(&mut self, caller: &str, key: &str, epoch: u64) -> Result<()> {
        if caller != MAIN {
            return Err(Error::Forbidden);
        }
        self.owned(caller, key, epoch)?.returned_seed = None;
        Ok(())
    }
    // Recovery and all send/upload paths must check ownership, not just open-tab UI.
    pub fn may_recover(&self, caller: &str, key: &str) -> bool {
        self.scopes.get(key).map_or(caller == MAIN, |scope| {
            scope.owner == caller
                && matches!(scope.phase, Phase::Owned)
                && !scope.close_pending
                && scope.returned_seed.is_none()
        })
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    const KEY: &str = "session:1";
    const CHILD: &str = "chat-test";
    const TOKEN: &str = "01234567890123456789012345678901";
    fn registry() -> Registry {
        let mut r = Registry::default();
        r.register(MAIN, KEY).unwrap();
        r
    }
    fn prepared() -> Registry {
        let mut r = registry();
        r.request_detach(MAIN, KEY).unwrap();
        r.prepare(MAIN, KEY, 1, "transfer", CHILD, TOKEN, "seed".into(), 0)
            .unwrap();
        r
    }
    fn committed() -> Registry {
        let mut r = prepared();
        r.claim_seed(CHILD, TOKEN, 1).unwrap();
        r.child_ready(CHILD, 1, 2).unwrap();
        r
    }
    #[test]
    fn busy_detach_queues_without_stopping_and_freezes_at_idle() {
        let mut r = registry();
        r.begin_activity(MAIN, KEY, 1, "turn").unwrap();
        assert_eq!(r.request_detach(MAIN, KEY), Ok(Action::Queued));
        assert_eq!(r.begin_activity(MAIN, KEY, 1, "upload"), Err(Error::Frozen));
        assert!(matches!(
            r.end_activity(MAIN, KEY, 1, "turn"),
            Ok(Some(Action::FreezeSnapshot { .. }))
        ));
        assert_eq!(r.owner(KEY), Some((MAIN, 1)));
    }
    #[test]
    fn multiple_busy_reasons_must_all_finish() {
        let mut r = registry();
        r.begin_activity(MAIN, KEY, 1, "upload").unwrap();
        r.begin_activity(MAIN, KEY, 1, "save").unwrap();
        r.request_detach(MAIN, KEY).unwrap();
        assert_eq!(r.end_activity(MAIN, KEY, 1, "upload"), Ok(None));
        assert!(matches!(
            r.end_activity(MAIN, KEY, 1, "save"),
            Ok(Some(Action::FreezeSnapshot { .. }))
        ));
    }
    #[test]
    fn only_bound_child_can_claim_once_and_ready() {
        let mut r = prepared();
        assert_eq!(
            r.claim_seed("preview-test", TOKEN, 1),
            Err(Error::Forbidden)
        );
        assert_eq!(r.claim_seed(CHILD, "bad", 1), Err(Error::Forbidden));
        assert_eq!(r.child_ready(CHILD, 1, 1), Err(Error::Forbidden));
        assert_eq!(r.claim_seed(CHILD, TOKEN, 1), Ok("seed".into()));
        assert_eq!(r.claim_seed(CHILD, TOKEN, 1), Err(Error::AlreadyClaimed));
        assert!(matches!(
            r.child_ready(CHILD, 1, 2),
            Ok(Action::Committed { epoch: 2, .. })
        ));
    }
    #[test]
    fn no_owner_change_before_ack_and_no_duplicate_owner_after() {
        let mut r = prepared();
        assert_eq!(r.owner(KEY), Some((MAIN, 1)));
        assert_eq!(r.begin_activity(MAIN, KEY, 1, "send"), Err(Error::Frozen));
        r.claim_seed(CHILD, TOKEN, 1).unwrap();
        r.child_ready(CHILD, 1, 2).unwrap();
        assert_eq!(
            r.begin_activity(MAIN, KEY, 1, "stale"),
            Err(Error::Forbidden)
        );
        assert_eq!(
            r.begin_activity(CHILD, KEY, 1, "stale"),
            Err(Error::StaleEpoch)
        );
        r.begin_activity(CHILD, KEY, 2, "new").unwrap();
    }
    #[test]
    fn repeated_open_focuses_the_existing_child() {
        let mut r = committed();
        assert_eq!(r.request_detach(MAIN, KEY), Ok(Action::Focus(CHILD.into())));
        assert_eq!(r.register(MAIN, KEY), Ok(Action::Focus(CHILD.into())));
    }
    #[test]
    fn expiry_restores_source_and_invalidates_seed() {
        let mut r = prepared();
        assert_eq!(
            r.expire(TRANSFER_TIMEOUT_MS),
            vec![(KEY.into(), CHILD.into())]
        );
        assert_eq!(r.owner(KEY), Some((MAIN, 1)));
        assert_eq!(
            r.claim_seed(CHILD, TOKEN, TRANSFER_TIMEOUT_MS),
            Err(Error::Forbidden)
        );
        r.begin_activity(MAIN, KEY, 1, "retry").unwrap();
    }
    #[test]
    fn ready_at_deadline_cannot_commit() {
        let mut r = prepared();
        r.claim_seed(CHILD, TOKEN, 1).unwrap();
        assert_eq!(
            r.child_ready(CHILD, 1, TRANSFER_TIMEOUT_MS),
            Err(Error::Expired)
        );
    }
    #[test]
    fn rollback_never_revokes_a_committed_owner() {
        let mut r = committed();
        assert_eq!(r.rollback(MAIN, KEY, 1), Err(Error::Forbidden));
        assert_eq!(r.owner(KEY), Some((CHILD, 2)));
    }
    #[test]
    fn busy_close_hides_until_current_activity_finishes_then_snapshots() {
        let mut r = committed();
        r.begin_activity(CHILD, KEY, 2, "turn").unwrap();
        assert_eq!(r.request_close(CHILD, 2), Ok(Action::HideUntilIdle));
        assert_eq!(r.begin_activity(CHILD, KEY, 2, "new"), Err(Error::Frozen));
        assert!(matches!(
            r.end_activity(CHILD, KEY, 2, "turn"),
            Ok(Some(Action::CloseSnapshot { .. }))
        ));
        assert!(matches!(
            r.commit_close(CHILD, 2, "draft restored".into()),
            Ok(Action::ReturnedToMain { epoch: 3, .. })
        ));
        assert_eq!(
            r.claim_returned(MAIN, KEY, 3),
            Ok(Some("draft restored".into()))
        );
        assert_eq!(
            r.claim_returned(MAIN, KEY, 3),
            Ok(Some("draft restored".into()))
        );
        assert_eq!(
            r.begin_activity(MAIN, KEY, 3, "premature-send"),
            Err(Error::Frozen)
        );
        r.acknowledge_returned(MAIN, KEY, 3).unwrap();
        assert_eq!(r.claim_returned(MAIN, KEY, 3), Ok(None));
        r.begin_activity(MAIN, KEY, 3, "restored-send").unwrap();
    }
    #[test]
    fn recovery_runs_only_in_the_owning_window() {
        let r = committed();
        assert!(!r.may_recover(MAIN, KEY));
        assert!(r.may_recover(CHILD, KEY));
    }
    #[test]
    fn child_cannot_request_detach_or_register_another_scope() {
        let mut r = committed();
        assert_eq!(r.register(CHILD, "session:2"), Err(Error::Forbidden));
        assert_eq!(r.request_detach(CHILD, KEY), Err(Error::Forbidden));
        assert_eq!(
            r.begin_activity(CHILD, "session:2", 2, "turn"),
            Err(Error::UnknownScope)
        );
    }
    #[test]
    fn failed_restore_keeps_the_returned_snapshot_retryable_until_the_matching_ack() {
        let mut r = committed();
        r.request_close(CHILD, 2).unwrap();
        r.commit_close(CHILD, 2, "retryable".into()).unwrap();
        assert_eq!(r.claim_returned(MAIN, KEY, 3), Ok(Some("retryable".into())));
        assert_eq!(r.claim_returned(MAIN, KEY, 3), Ok(Some("retryable".into())));
        assert_eq!(r.returned_scopes(), vec![(KEY.into(), 3)]);
        assert!(!r.may_recover(MAIN, KEY));
        assert_eq!(r.acknowledge_returned(MAIN, KEY, 2), Err(Error::StaleEpoch));
        assert_eq!(r.acknowledge_returned(CHILD, KEY, 3), Err(Error::Forbidden));
        assert_eq!(r.claim_returned(MAIN, KEY, 3), Ok(Some("retryable".into())));
        r.acknowledge_returned(MAIN, KEY, 3).unwrap();
        r.acknowledge_returned(MAIN, KEY, 3).unwrap();
        assert!(r.returned_scopes().is_empty());
        assert!(r.may_recover(MAIN, KEY));
    }
    #[test]
    fn rollback_is_idempotent_for_the_same_source_owner() {
        let mut r = prepared();
        r.rollback(MAIN, KEY, 1).unwrap();
        assert_eq!(r.rollback(MAIN, KEY, 1), Ok(Action::RolledBack));
        assert!(r.begin_activity(MAIN, KEY, 1, "new").is_ok());
    }
    #[test]
    fn queued_detach_drains_only_registered_queue_continuations() {
        let mut r = registry();
        r.begin_activity(MAIN, KEY, 1, "view-queue-1").unwrap();
        r.begin_activity(MAIN, KEY, 1, "turn-1").unwrap();
        r.request_detach(MAIN, KEY).unwrap();
        r.end_activity(MAIN, KEY, 1, "turn-1").unwrap();
        assert_eq!(
            r.begin_activity(MAIN, KEY, 1, "fresh-send"),
            Err(Error::Frozen)
        );
        assert_eq!(
            r.continue_activity(MAIN, KEY, 1, "turn-2", "unknown"),
            Err(Error::Frozen)
        );
        r.continue_activity(MAIN, KEY, 1, "turn-2", "view-queue-1")
            .unwrap();
        assert_eq!(r.end_activity(MAIN, KEY, 1, "view-queue-1"), Ok(None));
        assert!(matches!(
            r.end_activity(MAIN, KEY, 1, "turn-2"),
            Ok(Some(Action::FreezeSnapshot { .. }))
        ));
    }
    #[test]
    fn a_failed_close_can_restore_the_child_for_queue_or_attachment_repair() {
        let mut r = committed();
        r.request_close(CHILD, 2).unwrap();
        r.cancel_close(CHILD, 2).unwrap();
        assert_eq!(r.owner(KEY), Some((CHILD, 2)));
        r.begin_activity(CHILD, KEY, 2, "retry").unwrap();
    }
    #[test]
    fn reset_drops_old_seeds_and_never_reuses_the_old_epoch() {
        let mut r = committed();
        assert_eq!(r.reset(), vec![CHILD.to_string()]);
        assert_eq!(r.claim_seed(CHILD, TOKEN, 3), Err(Error::Forbidden));
        r.register(MAIN, KEY).unwrap();
        assert!(r.owner(KEY).unwrap().1 > 2);
        assert_eq!(
            r.begin_activity(MAIN, KEY, 2, "stale"),
            Err(Error::StaleEpoch)
        );
    }
    #[test]
    fn promotion_preserves_busy_token_completion() {
        let mut r = Registry::default();
        r.register(MAIN, "draft:1").unwrap();
        r.begin_activity(MAIN, "draft:1", 1, "turn").unwrap();
        r.promote(MAIN, "draft:1", "session:2", 1).unwrap();
        assert_eq!(r.end_activity(MAIN, "draft:1", 1, "turn"), Ok(None));
        assert_eq!(r.owner("session:2"), Some((MAIN, 1)));
    }
    #[test]
    fn oversized_seed_does_not_freeze_a_working_owner_permanently() {
        let mut r = registry();
        r.request_detach(MAIN, KEY).unwrap();
        assert_eq!(
            r.prepare(
                MAIN,
                KEY,
                1,
                "transfer",
                CHILD,
                TOKEN,
                "x".repeat(MAX_SEED_BYTES + 1),
                0
            ),
            Err(Error::Invalid)
        );
        r.rollback(MAIN, KEY, 1).unwrap();
        r.begin_activity(MAIN, KEY, 1, "new").unwrap();
    }
}
