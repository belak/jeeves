//! Front covers from the Cover Art Archive, which has them by MusicBrainz
//! release.

use std::sync::LazyLock;
use std::time::Duration;

use serde::Deserialize;
use ureq::Agent;

use super::musicbrainz::{USER_AGENT, nullable};
use crate::core::{Error, Result};

const URL: &str = "https://coverartarchive.org";

/// What an image's URL starts with in a listing. The same works with HTTPS.
const INSECURE: &str = "http://coverartarchive.org/";

const MAX_LISTING: u64 = 4 << 20;
const LISTING_TIMEOUT: Duration = Duration::from_secs(30);
/// Images are sent as they were uploaded, and some are large scans.
const MAX_IMAGE: u64 = 64 << 20;
const IMAGE_TIMEOUT: Duration = Duration::from_secs(120);

#[derive(Deserialize)]
struct Listing {
    #[serde(default, deserialize_with = "nullable")]
    images: Vec<Image>,
}

#[derive(Default, Deserialize)]
struct Image {
    #[serde(default, deserialize_with = "nullable")]
    front: bool,
    #[serde(default, deserialize_with = "nullable")]
    approved: bool,
    #[serde(default, deserialize_with = "nullable")]
    image: String,
}

/// Downloads a release's front cover in its original size, if there is one.
pub fn front(release: &str) -> Result<Option<Vec<u8>>> {
    let failed = |e: &dyn std::fmt::Display| {
        Error::Other(format!("can't read from the Cover Art Archive: {e}"))
    };
    let test_server = test_server();
    let base = test_server.as_deref().unwrap_or(URL);
    let url = format!("{base}/release/{release}");
    let listing =
        get(&url, LISTING_TIMEOUT, MAX_LISTING).map_err(|e| failed(&e))?;
    let Some(listing) = listing else {
        return Ok(None);
    };
    let listing: Listing =
        serde_json::from_slice(&listing).map_err(|e| failed(&e))?;
    let Some(url) = choose(&listing.images) else {
        return Ok(None);
    };
    let url = match url.strip_prefix(INSECURE) {
        Some(path) => format!("{URL}/{path}"),
        None => url.to_owned(),
    };
    get(&url, IMAGE_TIMEOUT, MAX_IMAGE)
        .map_err(|e| failed(&e))?
        .ok_or_else(|| failed(&format_args!("{url} doesn't exist")))
        .map(Some)
}

/// The URL of the first front cover, or of the first approved one if any is.
fn choose(images: &[Image]) -> Option<&str> {
    let fronts = images.iter().filter(|image| image.front);
    let first = fronts.min_by_key(|image| !image.approved);
    first.map(|image| image.image.as_str())
}

/// Returns `None` if there is no such thing.
fn get(
    url: &str,
    timeout: Duration,
    limit: u64,
) -> Result<Option<Vec<u8>>, ureq::Error> {
    static AGENT: LazyLock<Agent> = LazyLock::new(|| {
        Agent::config_builder()
            .http_status_as_error(false)
            .user_agent(USER_AGENT)
            .build()
            .into()
    });
    let request = AGENT.get(url).config().timeout_global(Some(timeout));
    let mut response = request.build().call()?;
    match response.status().as_u16() {
        200 => {
            let body = response.body_mut().with_config();
            body.limit(limit).read_to_vec().map(Some)
        }
        404 => Ok(None),
        status => Err(ureq::Error::StatusCode(status)),
    }
}

/// The server that tests use instead of the real one.
fn test_server() -> Option<String> {
    if cfg!(debug_assertions) {
        std::env::var("JEEVES_COVERART_URL").ok()
    } else {
        None
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn an_approved_front_comes_first() {
        let choose = |text: &str| {
            let listing: Listing = serde_json::from_str(text).unwrap();
            choose(&listing.images).map(str::to_owned)
        };
        let back = r#"{"front": false, "approved": true, "image": "back"}"#;
        let a = r#"{"id": 1, "front": true, "approved": false, "image": "a"}"#;
        let b = r#"{"id": "2", "front": true, "approved": true, "image": "b"}"#;
        let c = r#"{"front": true, "approved": true, "image": "c"}"#;
        for (images, want) in [
            (vec![back, a, b, c], Some("b")),
            (vec![back, a], Some("a")),
            (vec![back], None),
            (vec![], None),
        ] {
            let text = format!("{{\"images\": [{}]}}", images.join(","));
            assert_eq!(choose(&text).as_deref(), want);
        }
        assert_eq!(choose(r#"{"images": null}"#), None);
    }
}
