//! Typed transition actions with a stable textual form (`kind:target`).

use serde::{Deserialize, Deserializer, Serialize, Serializer};
use std::fmt;
use std::str::FromStr;

#[derive(Clone, Debug, PartialEq, Eq, PartialOrd, Ord, Hash)]
pub enum Action {
    /// Rolling-update one replica of the service from old to new version.
    Deploy(String),
    /// Apply an approved migration recipe.
    Migrate(String),
    /// Switch a feature flag to its target value.
    Flag(String),
    /// Drain a queue: wait until messages of non-produced classes are consumed.
    Drain(String),
    /// Invalidate a cache generation.
    Invalidate(String),
    /// Recovery only: move every replica of the service back to the old version.
    Rollback(String),
}

impl Action {
    pub fn kind(&self) -> &'static str {
        match self {
            Action::Deploy(_) => "deploy",
            Action::Migrate(_) => "migrate",
            Action::Flag(_) => "flag",
            Action::Drain(_) => "drain",
            Action::Invalidate(_) => "invalidate",
            Action::Rollback(_) => "rollback",
        }
    }

    pub fn target(&self) -> &str {
        match self {
            Action::Deploy(s)
            | Action::Migrate(s)
            | Action::Flag(s)
            | Action::Drain(s)
            | Action::Invalidate(s)
            | Action::Rollback(s) => s,
        }
    }
}

impl fmt::Display for Action {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{}:{}", self.kind(), self.target())
    }
}

#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ParseActionError(pub String);

impl fmt::Display for ParseActionError {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(
            f,
            "invalid action {:?}: expected <deploy|migrate|flag|drain|invalidate|rollback>:<target>",
            self.0
        )
    }
}

impl std::error::Error for ParseActionError {}

impl FromStr for Action {
    type Err = ParseActionError;
    fn from_str(s: &str) -> Result<Self, Self::Err> {
        let (k, t) = s
            .split_once(':')
            .ok_or_else(|| ParseActionError(s.to_string()))?;
        let valid_target = !t.is_empty()
            && t.len() <= 128
            && t.chars()
                .all(|c| c.is_ascii_alphanumeric() || "-_.".contains(c));
        if !valid_target {
            return Err(ParseActionError(s.to_string()));
        }
        let t = t.to_string();
        Ok(match k {
            "deploy" => Action::Deploy(t),
            "migrate" => Action::Migrate(t),
            "flag" => Action::Flag(t),
            "drain" => Action::Drain(t),
            "invalidate" => Action::Invalidate(t),
            "rollback" => Action::Rollback(t),
            _ => return Err(ParseActionError(s.to_string())),
        })
    }
}

impl Serialize for Action {
    fn serialize<S: Serializer>(&self, s: S) -> Result<S::Ok, S::Error> {
        s.serialize_str(&self.to_string())
    }
}

impl<'de> Deserialize<'de> for Action {
    fn deserialize<D: Deserializer<'de>>(d: D) -> Result<Self, D::Error> {
        let s = String::deserialize(d)?;
        s.parse().map_err(serde::de::Error::custom)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn roundtrip() {
        for s in [
            "deploy:api",
            "migrate:expand_orders",
            "flag:x.y",
            "drain:events",
            "invalidate:c",
            "rollback:api",
        ] {
            let a: Action = s.parse().unwrap();
            assert_eq!(a.to_string(), s);
        }
    }

    #[test]
    fn rejects_shell_like_targets() {
        for s in [
            "deploy:",
            "deploy:a b",
            "exec:rm",
            "migrate:$(rm -rf /)",
            "deploy:a;b",
            "noColon",
        ] {
            assert!(s.parse::<Action>().is_err(), "{s}");
        }
    }
}
