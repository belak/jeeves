use std::fs::File;
use std::io::Read;
use std::path::Path;

use quick_xml::events::{BytesStart, Event};
use quick_xml::{Reader, XmlVersion, escape};
use zip::ZipArchive;

use super::book::Book;
use crate::core::{Error, Result};

/// The most to read of one XML file, in case an archive is malicious.
const MAX_XML_BYTES: u64 = 16 * 1024 * 1024;

pub fn read(path: &Path) -> Result<Book> {
    let file = File::open(path).map_err(|e| Error::io(path, e))?;
    package(file)
        .and_then(|xml| elements(&xml))
        .map(|elements| book(&elements))
        .map_err(|e| Error::invalid(path, e))
}

/// Reads the package document, which holds the metadata.
fn package(file: File) -> Result<String, String> {
    let mut zip = ZipArchive::new(file).map_err(|e| e.to_string())?;
    let container = entry(&mut zip, "META-INF/container.xml")?;
    let container = elements(&container)?;
    let path = container
        .iter()
        .find(|e| e.name == "rootfile")
        .and_then(|e| e.attr("full-path"))
        .ok_or("container.xml names no package document")?;
    entry(&mut zip, path)
}

fn entry(zip: &mut ZipArchive<File>, name: &str) -> Result<String, String> {
    let entry = zip.by_name(name).map_err(|e| format!("{name}: {e}"))?;
    let mut text = String::new();
    entry
        .take(MAX_XML_BYTES)
        .read_to_string(&mut text)
        .map_err(|e| format!("{name}: {e}"))?;
    Ok(text)
}

/// An XML element, with names stripped of their namespace prefix.
#[derive(Default)]
struct Element {
    name: String,
    attrs: Vec<(String, String)>,
    text: String,
}

impl Element {
    fn attr(&self, name: &str) -> Option<&str> {
        let attr = self.attrs.iter().find(|(n, _)| n == name);
        attr.map(|(_, value)| value.as_str())
    }

    /// The text with runs of white space collapsed, if there is any.
    fn text(&self) -> Option<String> {
        let words: Vec<_> = self.text.split_whitespace().collect();
        (!words.is_empty()).then(|| words.join(" "))
    }
}

/// Lists every element in the order they end.
fn elements(xml: &str) -> Result<Vec<Element>, String> {
    let mut reader = Reader::from_str(xml.trim_start_matches('\u{feff}'));
    let mut open: Vec<Element> = Vec::new();
    let mut done = Vec::new();
    loop {
        let event = reader.read_event().map_err(|e| e.to_string())?;
        let text = match event {
            Event::Start(start) => {
                open.push(element(&start)?);
                continue;
            }
            Event::Empty(start) => {
                done.push(element(&start)?);
                continue;
            }
            Event::End(_) => {
                done.extend(open.pop());
                continue;
            }
            Event::Eof => return Ok(done),
            Event::Text(text) => text.into_inner().into_owned(),
            Event::CData(data) => data.into_inner().into_owned(),
            Event::GeneralRef(entity) => {
                let entity = format!("&{};", &*entity);
                let text = escape::unescape(&entity);
                text.map_err(|e| e.to_string())?.into_owned()
            }
            _ => continue,
        };
        if let Some(element) = open.last_mut() {
            element.text.push_str(&text);
        }
    }
}

fn element(start: &BytesStart) -> Result<Element, String> {
    let mut attrs = Vec::new();
    for attr in start.attributes() {
        let attr = attr.map_err(|e| e.to_string())?;
        let value = attr
            .normalized_value(XmlVersion::Implicit1_0)
            .map_err(|e| e.to_string())?;
        let name = attr.key.local_name().as_ref().to_owned();
        attrs.push((name, value.into_owned()));
    }
    Ok(Element {
        name: start.local_name().as_ref().to_owned(),
        attrs,
        text: String::new(),
    })
}

fn book(elements: &[Element]) -> Book {
    let first = |name: &str| {
        elements
            .iter()
            .filter(|e| e.name == name)
            .find_map(Element::text)
    };
    // EPUB 3 writes <meta property="...">, and says more about an element
    // with <meta refines="#id" ...>.
    let property = |name: &str, refines: Option<&str>| {
        elements
            .iter()
            .filter(|e| e.name == "meta" && e.attr("property") == Some(name))
            .find(|e| {
                e.attr("refines").and_then(|r| r.strip_prefix('#')) == refines
            })
    };
    // calibre, and most EPUB 2 files, write <meta name="..." content="...">.
    let named = |name: &str| {
        elements
            .iter()
            .filter(|e| e.name == "meta" && e.attr("name") == Some(name))
            .find_map(|e| e.attr("content"))
            .map(str::to_owned)
    };

    let is_author = |e: &&Element| {
        let refined = || {
            let id = e.attr("id")?;
            property("role", Some(id))?.text()
        };
        let role = e.attr("role").map(str::to_owned).or_else(refined);
        role.is_none_or(|role| role == "aut")
    };
    let authors: Vec<_> = elements
        .iter()
        .filter(|e| e.name == "creator")
        .filter(is_author)
        .filter_map(Element::text)
        .collect();

    let collection = property("belongs-to-collection", None);
    let position = collection
        .and_then(|c| property("group-position", Some(c.attr("id")?)))
        .and_then(Element::text);
    // Dates often carry a time, as in 1813-01-28T00:00:00+00:00.
    let date = first("date")
        .map(|d| d.split('T').next().unwrap_or_default().to_owned());

    Book {
        title: first("title"),
        authors: (!authors.is_empty()).then_some(authors),
        series: collection
            .and_then(Element::text)
            .or_else(|| named("calibre:series")),
        series_index: position.or_else(|| named("calibre:series_index")),
        date,
        publisher: first("publisher"),
        language: first("language"),
        description: first("description"),
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn parse(metadata: &str) -> Book {
        let xml = format!("<package><metadata>{metadata}</metadata></package>");
        book(&elements(&xml).unwrap())
    }

    #[test]
    fn epub2_with_calibre_series() {
        let got = parse(
            r#"<dc:title>Pride &amp; Prejudice &#x2013; A
                 Novel</dc:title>
               <dc:creator opf:role="aut">Jane Austen</dc:creator>
               <dc:creator opf:role="ill">Hugh Thomson</dc:creator>
               <dc:date>1813-01-28T00:00:00+00:00</dc:date>
               <meta name="calibre:series" content="Classics &amp; Co"/>
               <meta name="calibre:series_index" content="2.0"/>"#,
        );
        let want = Book {
            title: Some("Pride & Prejudice \u{2013} A Novel".into()),
            authors: Some(vec!["Jane Austen".into()]),
            date: Some("1813-01-28".into()),
            series: Some("Classics & Co".into()),
            series_index: Some("2.0".into()),
            ..Book::default()
        };
        assert_eq!(got, want);
    }

    #[test]
    fn epub3_with_refinements() {
        let got = parse(
            r##"<dc:title>Good Omens</dc:title>
               <dc:creator id="a">Terry Pratchett</dc:creator>
               <dc:creator id="b">Neil Gaiman</dc:creator>
               <dc:creator id="c">Someone Else</dc:creator>
               <meta refines="#a" property="role">aut</meta>
               <meta refines="#c" property="role">trl</meta>
               <meta property="belongs-to-collection" id="s">Omens</meta>
               <meta refines="#s" property="group-position">1</meta>"##,
        );
        let want = Book {
            title: Some("Good Omens".into()),
            authors: Some(vec!["Terry Pratchett".into(), "Neil Gaiman".into()]),
            series: Some("Omens".into()),
            series_index: Some("1".into()),
            ..Book::default()
        };
        assert_eq!(got, want);
    }
}
