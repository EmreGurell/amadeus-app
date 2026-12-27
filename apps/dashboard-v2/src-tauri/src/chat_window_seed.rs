//! Wire schema for future source integration. serde and serde_json already exist in the app.
use serde::{Deserialize, Serialize};
#[derive(Debug, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Seed {
    pub version: u8,
    pub scope_key: String,
    pub scope_revision: u64,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub scroll_top: Option<f64>,
    pub route: Route,
    pub composer: Composer,
    pub attachments: Vec<Metadata>,
}
#[derive(Debug, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Route {
    pub page: String,
    pub session_id: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub draft_id: Option<i64>,
}
#[derive(Debug, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Composer {
    pub text: String,
    pub skill_ids: Vec<String>,
    pub project_id: Option<i64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub chat_project_id: Option<i64>,
    pub env: String,
    pub target: Option<Target>,
    pub approval_mode: ApprovalMode,
    pub plan_mode: bool,
}
#[derive(Debug, Serialize, Deserialize)]
#[serde(tag = "kind", rename_all = "lowercase", deny_unknown_fields)]
pub enum Target {
    #[serde(rename_all = "camelCase")]
    Agent { agent_id: String },
    #[serde(rename_all = "camelCase")]
    Brand {
        brand: String,
        #[serde(skip_serializing_if = "Option::is_none")]
        account_id: Option<String>,
        #[serde(skip_serializing_if = "Option::is_none")]
        model: Option<String>,
        #[serde(skip_serializing_if = "Option::is_none")]
        effort: Option<String>,
        #[serde(skip_serializing_if = "Option::is_none")]
        fast: Option<bool>,
    },
}
#[derive(Debug, Serialize, Deserialize)]
pub enum ApprovalMode {
    #[serde(rename = "ask")]
    Ask,
    #[serde(rename = "auto_risky")]
    AutoRisky,
    #[serde(rename = "full_auto")]
    FullAuto,
}
#[derive(Debug, Serialize, Deserialize)]
#[serde(rename_all = "camelCase", deny_unknown_fields)]
pub struct Metadata {
    pub id: String,
    pub name: String,
    pub kind: Kind,
    pub mime: String,
    pub size: u64,
    pub environment_id: String,
}
#[derive(Debug, Serialize, Deserialize)]
#[serde(rename_all = "lowercase")]
pub enum Kind {
    Image,
    Pdf,
    Text,
}
const JS_SAFE: u64 = 9_007_199_254_740_991;
fn bounded(s: &str, max: usize) -> bool {
    !s.trim().is_empty() && s.len() <= max && !s.chars().any(|c| c.is_control())
}
fn positive(id: i64) -> bool {
    id > 0 && id as u64 <= JS_SAFE
}
impl Seed {
    pub fn validate(&self, expected_scope: &str) -> Result<(), String> {
        let invalid = || "Geçersiz sohbet taşıma verisi".to_string();
        if self.version != 1
            || self.route.page != "chat"
            || self.scope_key != expected_scope
            || !bounded(&self.scope_key, 128)
            || self.scope_revision > JS_SAFE
        {
            return Err(invalid());
        }
        let expected = match self.route.session_id {
            Some(id) if positive(id) && self.route.draft_id.is_none() => format!("session:{id}"),
            None => match self.route.draft_id {
                Some(id) if id >= 0 && id as u64 <= JS_SAFE => format!("draft:{id}"),
                _ => return Err(invalid()),
            },
            _ => return Err(invalid()),
        };
        if expected != self.scope_key
            || self.composer.text.len() > 256 * 1024
            || self.composer.skill_ids.len() > 100
            || !bounded(&self.composer.env, 256)
            || self.attachments.len() > 10
            || self
                .scroll_top
                .is_some_and(|x| !x.is_finite() || x < 0.0 || x > JS_SAFE as f64)
            || self.composer.project_id.is_some_and(|id| !positive(id))
            || self
                .composer
                .chat_project_id
                .is_some_and(|id| !positive(id))
        {
            return Err(invalid());
        }
        let unique_skills: std::collections::HashSet<_> = self.composer.skill_ids.iter().collect();
        if unique_skills.len() != self.composer.skill_ids.len()
            || self.composer.skill_ids.iter().any(|id| !bounded(id, 256))
        {
            return Err(invalid());
        }
        if let Some(target) = &self.composer.target {
            match target {
                Target::Agent { agent_id } => {
                    if !bounded(agent_id, 256) {
                        return Err(invalid());
                    }
                }
                Target::Brand {
                    brand,
                    account_id,
                    model,
                    effort,
                    ..
                } => {
                    if !bounded(brand, 64)
                        || account_id.as_ref().is_some_and(|x| !bounded(x, 256))
                        || model.as_ref().is_some_and(|x| !bounded(x, 256))
                        || effort.as_ref().is_some_and(|x| !bounded(x, 64))
                    {
                        return Err(invalid());
                    }
                }
            }
        }
        let mut ids = std::collections::HashSet::new();
        for item in &self.attachments {
            if !bounded(&item.id, 256)
                || !ids.insert(&item.id)
                || item.size > 20 * 1024 * 1024
                || !bounded(&item.name, 1024)
                || !bounded(&item.mime, 256)
                || item.environment_id != self.composer.env
            {
                return Err(invalid());
            }
        }
        if serde_json::to_vec(self).map_err(|_| invalid())?.len() > 512 * 1024 {
            return Err(invalid());
        }
        Ok(())
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    fn fixture() -> serde_json::Value {
        serde_json::json!({"version":1,"scopeKey":"draft:1","scopeRevision":0,
          "route":{"page":"chat","sessionId":null,"draftId":1},
          "composer":{"text":"hello\nworld","skillIds":[],"projectId":null,"chatProjectId":2,
            "target":{"kind":"brand","brand":"claude"},"env":"local","approvalMode":"ask","planMode":false},
          "attachments":[],"scrollTop":42.5})
    }
    fn valid(value: serde_json::Value) -> bool {
        serde_json::from_value::<Seed>(value)
            .ok()
            .is_some_and(|seed| seed.validate(&seed.scope_key).is_ok())
    }
    #[test]
    fn accepts_normalized_draft_and_preserves_optional_fields() {
        let seed: Seed = serde_json::from_value(fixture()).unwrap();
        assert!(seed.validate("draft:1").is_ok());
        let out = serde_json::to_value(seed).unwrap();
        assert_eq!(out["composer"]["chatProjectId"], 2);
        assert_eq!(out["scrollTop"], 42.5);
        assert!(out["composer"]["target"].get("accountId").is_none());
    }
    #[test]
    fn session_roundtrip_omits_draft_id() {
        let mut v = fixture();
        v["scopeKey"] = serde_json::json!("session:2");
        v["route"] = serde_json::json!({"page":"chat","sessionId":2});
        let seed: Seed = serde_json::from_value(v).unwrap();
        assert!(seed.validate("session:2").is_ok());
        assert!(serde_json::to_value(seed).unwrap()["route"]
            .get("draftId")
            .is_none());
    }
    #[test]
    fn rejects_unknown_auth_fields() {
        let mut v = fixture();
        v["composer"]["credentials"] = serde_json::json!("fixture");
        assert!(!valid(v));
    }
    #[test]
    fn rejects_unsafe_and_ambiguous_routes() {
        let mut v = fixture();
        v["route"]["draftId"] = serde_json::json!(-1);
        assert!(!valid(v));
        let mut v = fixture();
        v["route"]["sessionId"] = serde_json::json!(2);
        v["scopeKey"] = serde_json::json!("session:2");
        assert!(!valid(v));
        let mut v = fixture();
        v["scopeRevision"] = serde_json::json!(9_007_199_254_740_992_u64);
        assert!(!valid(v));
    }
    #[test]
    fn enforces_utf8_target_bounds() {
        let mut v = fixture();
        v["composer"]["target"]["model"] = serde_json::json!("ğ".repeat(129));
        assert!(!valid(v));
        let mut v = fixture();
        v["composer"]["target"]["model"] = serde_json::json!("ğ".repeat(128));
        assert!(valid(v));
    }
    #[test]
    fn validates_attachment_environment_and_unique_ids() {
        let mut v = fixture();
        let att = serde_json::json!({"id":"a","name":"a.txt","mime":"text/plain","kind":"text","size":1,"environmentId":"other"});
        v["attachments"] = serde_json::json!([att]);
        assert!(!valid(v.clone()));
        v["attachments"][0]["environmentId"] = serde_json::json!("local");
        assert!(valid(v.clone()));
        let att = v["attachments"][0].clone();
        v["attachments"] = serde_json::json!([att.clone(), att]);
        assert!(!valid(v));
    }
    #[test]
    fn allows_100_skill_ids_and_rejects_overflow() {
        let mut v = fixture();
        v["composer"]["skillIds"] =
            serde_json::json!((0..100).map(|i| format!("skill-{i}")).collect::<Vec<_>>());
        assert!(valid(v.clone()));
        v["composer"]["skillIds"] = serde_json::json!(vec!["skill"; 101]);
        assert!(!valid(v));
    }
}
