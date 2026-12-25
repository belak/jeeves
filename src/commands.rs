use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io::{self, IsTerminal, Write};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::Duration;

use crate::core::{
    self, Cache, Error, Input, Length, Library, Plan, Preview, Previews,
    Removal, Result, Source, Spool, apply, chosen_cover, count,
    init as init_library, plan, plan_shown, printable, recover, render,
    render_masked, render_previews, size,
};
use crate::kinds;

pub fn report(e: &Error) {
    eprintln!("error: {e}");
    if let Some(help) = e.help() {
        eprintln!("help: {help}");
    }
}

pub fn init(kind: &str) -> Result<bool> {
    let path = init_library(Path::new("."), kind, kinds::find)?;
    println!("created {}", path.display());
    Ok(true)
}

pub fn status(paths: &[PathBuf]) -> Result<bool> {
    let (library, items) = find(paths)?;
    let cache = Cache::open();
    let (mut outdated, mut failed) = (0, 0);
    for item in &items {
        match plan(&library, &cache, item) {
            Ok(plan) => {
                warn(&plan);
                if !plan.changes.is_empty() {
                    let changes = count(plan.changes.len(), "change");
                    println!("{}: {changes}", show(item));
                    outdated += 1;
                }
            }
            Err(e) => {
                report(&e);
                failed += 1;
            }
        }
    }
    let mut summary = count(items.len(), "item");
    if outdated > 0 {
        summary += &format!(", {outdated} out of date");
    }
    if failed > 0 {
        summary += &format!(", {}", count(failed, "error"));
    }
    println!("{summary}");
    Ok(failed == 0)
}

/// How a command that changes files is approved.
#[derive(clap::Args)]
struct Approval {
    /// Stop after showing the changes
    #[arg(long)]
    dry_run: bool,
    /// Make the changes without asking
    #[arg(long, conflicts_with = "dry_run")]
    yes: bool,
}

impl Approval {
    /// Asks whether to go on, unless that is settled already.
    fn given(&self, question: &str) -> Result<bool> {
        if self.dry_run {
            return Ok(false);
        }
        if self.yes {
            return Ok(true);
        }
        let question = format!("{question} [y/N] ");
        let answer = ask(&question)?.unwrap_or_default();
        let yes = matches!(answer.as_str(), "y" | "Y" | "yes");
        if !yes {
            println!("nothing was changed");
        }
        Ok(yes)
    }

    /// Finishes what an interrupted run left, and returns where the item is.
    fn settle(&self, library: &Library, item: PathBuf) -> Result<PathBuf> {
        if self.dry_run {
            return Ok(item);
        }
        let (now_at, finished) = recover(library, &item)?;
        if finished {
            println!("finished interrupted renames: {}", show(&now_at));
        }
        Ok(now_at)
    }
}

const CHANGE: &str = "Make these changes?";

#[derive(clap::Args)]
pub struct Fix {
    #[command(flatten)]
    approval: Approval,
    /// Show every change, including IDs and sort names
    #[arg(long)]
    all: bool,
    /// Folders to look in
    #[arg(default_value = ".")]
    paths: Vec<PathBuf>,
}

impl Fix {
    pub fn run(&self) -> Result<bool> {
        let (library, items) = find(&self.paths)?;
        if !self.approval.dry_run && !library.kind.can_write() {
            return Err(Error::Other(
                "this kind of library can't be written yet, only --dry-run"
                    .into(),
            ));
        }
        let cache = Cache::open();
        let mut ok = true;
        let mut plans = Vec::new();
        let mut previews = Previews::new();
        for item in items {
            let settled = self.approval.settle(&library, item);
            match settled.and_then(|item| {
                plan_shown(&library, &cache, &item, &mut previews)
            }) {
                Ok(plan) => {
                    warn(&plan);
                    if !plan.changes.is_empty() {
                        plans.push(plan);
                    }
                }
                Err(e) => {
                    report(&e);
                    ok = false;
                }
            }
        }

        for plan in &plans {
            println!("{}", show_plan(&library, plan, self.all));
            draw(&plan.previews);
        }
        note_undrawn(&previews);
        if plans.is_empty() {
            println!("no changes");
            return Ok(ok);
        }
        if plans.len() > 1 {
            let total = plans.iter().map(|p| p.changes.len()).sum();
            let items = count(plans.len(), "item");
            println!("{} to {items}", count(total, "change"));
        }
        if !self.approval.given(CHANGE)? {
            return Ok(ok);
        }
        let done = apply_all(&library, &cache, &plans);
        println!("fixed {}", count(done, "item"));
        Ok(ok && done == plans.len())
    }
}

/// Where an import gets its values.
enum Choice {
    /// The entry with this ID in the metadata source.
    Entry(String),
    /// The files themselves.
    KeepTags,
}

/// The answer to the prompt that means `--keep-tags`.
const KEEP_TAGS: &str = "tags";

#[derive(clap::Args)]
pub struct Import {
    #[command(flatten)]
    approval: Approval,
    /// Show every change, including IDs and sort names
    #[arg(long)]
    all: bool,
    /// The metadata to use, as an ID or URL
    #[arg(long, value_name = "ID")]
    metadata: Option<String>,
    /// Use no metadata source, and keep the files' tags as overrides
    #[arg(long, conflicts_with = "metadata")]
    keep_tags: bool,
    /// The JPEG or PNG to use as the cover, whatever else there is
    #[arg(long, value_name = "FILE")]
    cover: Option<PathBuf>,
    /// The folder to import, which is left alone
    input: PathBuf,
}

impl Import {
    pub fn run(&self) -> Result<bool> {
        let library = Library::find(Path::new("."), kinds::find)?;
        let cover = self.cover.as_deref();
        let cover = cover.map(|path| chosen_cover(&library, path));
        let cover = cover.transpose()?;
        let source = source(&library)?;
        let input = Input::read(&library, source, &self.input, cover)?;

        let choice = if self.keep_tags {
            Choice::KeepTags
        } else if let Some(text) = &self.metadata {
            Choice::Entry(parse_id(source, text)?)
        } else if let Some(id) = source.identify(&input.files) {
            Choice::Entry(id)
        } else if let Some(choice) = self.choose(source, &input)? {
            choice
        } else {
            println!("nothing was imported");
            return Ok(true);
        };
        let cache = Cache::open();
        let import = match choice {
            Choice::Entry(id) => {
                let entry = source.fetch(&id)?;
                println!("{}\n{}\n", entry.id, printable(&entry.description));
                core::Import::matched(&library, source, &cache, &input, &entry)?
            }
            Choice::KeepTags => {
                core::Import::unmatched(&library, source, &cache, &input)?
            }
        };

        for warning in &import.warnings {
            eprintln!("warning: {}", printable(warning));
        }
        warn_lengths(&import.lengths);
        if !import.absent.is_empty() {
            let absent: Vec<_> =
                import.absent.iter().map(|key| printable(&key.0)).collect();
            eprintln!("warning: no file for {}", absent.join(", "));
        }
        let schema = library.kind.schema();
        let target = &import.target;
        let (changes, unused) = (&import.changes, &import.unused);
        println!("{}", render(schema, target, changes, unused, self.all));
        for (what, files) in import.conversions(&library) {
            println!("{} will be {what}\n", count(files, "file"));
        }
        let mut previews = Previews::new();
        draw(&import.previews(&library, &mut previews));
        note_undrawn(&previews);
        if !self.approval.given("Import this?")? {
            if !self.approval.dry_run && import.chose_cover() {
                eprintln!("help: choose another cover with --cover FILE");
            }
            return Ok(true);
        }
        let (item, saved) = import.run(&library, source, &cache)?;
        println!("imported {}", show(&item));
        if saved > 0 {
            println!("saved {}", size(saved));
        }
        Ok(true)
    }

    /// Asks which entry the input is. Returns `None` if the user gives up.
    fn choose(
        &self,
        source: &dyn Source,
        input: &Input,
    ) -> Result<Option<Choice>> {
        if self.approval.yes || !io::stdin().is_terminal() {
            return Err(Error::Other(
                "the files don't say what they are, so use --metadata ID \
                 or --keep-tags"
                    .into(),
            ));
        }
        println!("searching for a match");
        let mut found = source.search(&input.files, None);
        loop {
            let candidates = match found {
                Ok(candidates) => candidates,
                Err(e) => {
                    report(&e);
                    Vec::new()
                }
            };
            if candidates.is_empty() {
                println!("found nothing");
            }
            for (i, candidate) in candidates.iter().enumerate() {
                let description = printable(&candidate.description);
                println!("  {}. {description}", i + 1);
            }
            println!(
                "Enter a number, {}, \"{KEEP_TAGS}\" to keep the files' tags, or \
                 nothing to stop.",
                source.search_help()
            );
            let Some(answer) = ask("> ")?.filter(|a| !a.is_empty()) else {
                return Ok(None);
            };
            if answer == KEEP_TAGS {
                return Ok(Some(Choice::KeepTags));
            }
            if let Some(id) = source.parse_id(&answer) {
                return Ok(Some(Choice::Entry(id)));
            }
            let number = answer.parse::<usize>().ok();
            let picked = number.and_then(|n| candidates.get(n.checked_sub(1)?));
            if let Some(candidate) = picked {
                return Ok(Some(Choice::Entry(candidate.id.clone())));
            }
            found = match number {
                // More likely a slip than an album called "12".
                Some(_) if !candidates.is_empty() => Ok(candidates),
                _ => source.search(&input.files, Some(&answer)),
            };
        }
    }
}

#[derive(clap::Args)]
pub struct Edit {
    #[command(flatten)]
    approval: Approval,
    /// Show every change, including IDs and sort names
    #[arg(long)]
    all: bool,
    /// The item's folder
    #[arg(default_value = ".")]
    item: PathBuf,
}

impl Edit {
    pub fn run(&self) -> Result<bool> {
        let (library, items) = find(std::slice::from_ref(&self.item))?;
        let item = only(&self.item, items)?;
        let item = self.approval.settle(&library, item)?;
        let cache = Cache::open();
        let edit = core::Edit::new(&library, &cache, &item)?;

        let editor = Editor::new()?;
        let mut text = edit.text.clone();
        let mut previews = Previews::new();
        let plan = loop {
            let saved = match editor.run(&text) {
                Ok(saved) => saved,
                Err(e) => {
                    editor.discard();
                    return Err(e);
                }
            };
            match edit.plan(&library, &cache, &mut previews, &saved) {
                Ok(Some(plan)) => break plan,
                Ok(None) => {
                    println!("no changes");
                    editor.discard();
                    return Ok(true);
                }
                Err(e) => report(&e),
            }
            let again = io::stdin().is_terminal()
                && ask("Edit it again? [Y/n] ")?
                    .is_some_and(|a| matches!(a.as_str(), "" | "y" | "Y"));
            if !again {
                return Err(editor.kept());
            }
            text = saved;
        };

        warn(&plan);
        // Overrides that change nothing else were seen in the editor.
        let settled = plan.changes.is_empty();
        if settled {
            println!("no changes to the files");
        } else {
            println!("{}", show_plan(&library, &plan, self.all));
            draw(&plan.previews);
            note_undrawn(&previews);
        }
        if self.approval.dry_run {
            editor.discard();
            return Ok(true);
        }
        let approved = match settled {
            true => Ok(true),
            false => self.approval.given(CHANGE),
        };
        match approved.and_then(|yes| match yes {
            true => apply(&library, &cache, &plan).map(Some),
            false => Ok(None),
        }) {
            Ok(Some(item)) => {
                editor.discard();
                println!("edited {}", show(&item));
                Ok(true)
            }
            Ok(None) => {
                println!("your edit is kept in {}", editor.path().display());
                Ok(true)
            }
            Err(e) => {
                report(&e);
                Err(editor.kept())
            }
        }
    }
}

/// The user's editor, and the file it works on.
struct Editor {
    dir: PathBuf,
}

impl Editor {
    fn new() -> Result<Self> {
        let dir =
            std::env::temp_dir().join(format!("jeeves-{}", std::process::id()));
        fs::create_dir(&dir).map_err(|e| Error::io(&dir, e))?;
        Ok(Editor { dir })
    }

    fn path(&self) -> PathBuf {
        self.dir.join("overrides.toml")
    }

    /// Returns the text as the user saved it.
    fn run(&self, text: &str) -> Result<String> {
        let path = self.path();
        fs::write(&path, text).map_err(|e| Error::io(&path, e))?;
        let set = |name| std::env::var(name).ok().filter(|v| !v.is_empty());
        let editor = set("VISUAL")
            .or_else(|| set("EDITOR"))
            .unwrap_or_else(|| "vi".into());
        // The variable can hold arguments too, as in "code --wait".
        let status = Command::new("sh")
            .args(["-c", &format!("{editor} \"$@\""), &editor])
            .arg(&path)
            .status()
            .map_err(|e| Error::io(Path::new("sh"), e))?;
        if !status.success() {
            return Err(Error::Other(format!(
                "the editor failed, so nothing was changed: {editor}"
            )));
        }
        fs::read_to_string(&path).map_err(|e| Error::io(&path, e))
    }

    fn discard(&self) {
        let _ = fs::remove_dir_all(&self.dir);
    }

    fn kept(&self) -> Error {
        let path = self.path();
        Error::Other(format!("not saved, but kept in {}", path.display()))
    }
}

#[derive(clap::Args)]
pub struct Update {
    #[command(flatten)]
    approval: Approval,
    /// Show every change, including IDs and sort names
    #[arg(long)]
    all: bool,
    /// Switch the item to other metadata, given as an ID or URL
    #[arg(long, value_name = "ID")]
    metadata: Option<String>,
    /// Folders to look in
    #[arg(default_value = ".")]
    paths: Vec<PathBuf>,
}

impl Update {
    pub fn run(&self) -> Result<bool> {
        let (library, mut items) = find(&self.paths)?;
        let source = source(&library)?;
        let id = match &self.metadata {
            Some(text) => {
                items = [only(&self.paths[0], items)?].into();
                Some(parse_id(source, text)?)
            }
            None => None,
        };
        let cache = Cache::open();
        let mut ok = true;
        let mut plans = Vec::new();
        let mut spool = Spool::default();
        let mut previews = Previews::new();
        for item in items {
            let update =
                self.approval
                    .settle(&library, item.clone())
                    .and_then(|item| {
                        let id = id.as_deref();
                        core::update(
                            &library,
                            source,
                            &cache,
                            &mut spool,
                            &mut previews,
                            &item,
                            id,
                        )
                    });
            match update {
                Ok(update) => {
                    warn_about(&item, &update.warnings);
                    let Some(plan) = update.plan else {
                        continue;
                    };
                    warn(&plan);
                    warn_lengths(&update.lengths);
                    if plan.changes.is_empty() {
                        println!("{}\n  only its lockfile", show(&plan.item));
                    } else {
                        print!("{}", show_plan(&library, &plan, self.all));
                    }
                    println!("{}", render_masked(&update.masked));
                    draw(&plan.previews);
                    plans.push(plan);
                }
                // What was fetched before still works.
                Err(e @ Error::NoEntry(_)) if id.is_none() => {
                    eprintln!("warning: {}: {e}", show(&item));
                }
                Err(e) => {
                    report(&e);
                    ok = false;
                }
            }
        }
        if plans.is_empty() {
            println!("no changes");
            return Ok(ok);
        }
        note_undrawn(&previews);
        if !self.approval.given(CHANGE)? {
            return Ok(ok);
        }
        let done = apply_all(&library, &cache, &plans);
        println!("updated {}", count(done, "item"));
        Ok(ok && done == plans.len())
    }
}

#[derive(clap::Args)]
pub struct Rm {
    #[command(flatten)]
    approval: Approval,
    /// Files to remove, which can be gone already
    #[arg(required = true)]
    files: Vec<PathBuf>,
}

impl Rm {
    pub fn run(&self) -> Result<bool> {
        let mut library = None;
        let mut items: BTreeMap<PathBuf, Vec<String>> = BTreeMap::new();
        for path in &self.files {
            let dir = match path.parent() {
                Some(dir) if !dir.as_os_str().is_empty() => dir,
                _ => Path::new("."),
            };
            let library = match &library {
                Some(library) => library,
                None => library.insert(Library::find(dir, kinds::find)?),
            };
            let name = path.file_name().filter(|_| !path.is_dir());
            let (Some(name), Some(item)) = (name, library.item(dir)?) else {
                return Err(Error::invalid(path, "not a file of an item"));
            };
            let names = items.entry(item).or_default();
            let name = name.to_string_lossy().into_owned();
            if !names.contains(&name) {
                names.push(name);
            }
        }
        let Some(library) = library else {
            return Ok(true);
        };

        let mut removals = Vec::new();
        for (item, names) in items {
            // An item that moved isn't where the paths say it is.
            let now_at = self.approval.settle(&library, item.clone())?;
            if now_at != item {
                return Err(Error::Changed(item));
            }
            removals.push(Removal::new(&library, &item, &names)?);
        }
        for removal in &removals {
            println!("{}", show(&removal.item));
            for (key, name) in &removal.files {
                println!("  {} removed:", printable(&key.0));
                println!("    - {}", printable(name));
            }
        }
        println!();
        if !self.approval.given("Remove these files?")? {
            return Ok(true);
        }
        let mut removed = 0;
        for removal in &removals {
            removal.run(&library)?;
            removed += removal.files.len();
        }
        println!("removed {}", count(removed, "file"));
        Ok(true)
    }
}

fn show_plan(library: &Library, plan: &Plan, all: bool) -> String {
    let schema = library.kind.schema();
    render(schema, &plan.item, &plan.changes, &plan.unused, all)
}

/// Draws images in the terminal. The review works without them.
fn draw(previews: &[Preview]) {
    let mut out = io::stdout().lock();
    let _ = out.write_all(render_previews(previews).as_bytes());
    let _ = out.flush();
}

fn note_undrawn(previews: &Previews) {
    if previews.undrawn > 0 {
        println!("{} not drawn\n", count(previews.undrawn, "more image"));
    }
}

/// Applies each plan and reports errors. Returns how many worked.
fn apply_all(library: &Library, cache: &Cache, plans: &[Plan]) -> usize {
    let mut done = 0;
    for plan in plans {
        match apply(library, cache, plan) {
            Ok(_) => done += 1,
            Err(e) => report(&e),
        }
    }
    done
}

fn source(library: &Library) -> Result<&'static dyn Source> {
    library.kind.source().ok_or_else(|| {
        Error::Other("this kind of library has no metadata source yet".into())
    })
}

fn parse_id(source: &dyn Source, text: &str) -> Result<String> {
    source
        .parse_id(text)
        .ok_or_else(|| Error::Other(format!("not a metadata ID: {text}")))
}

/// The item at `path`, for commands that work on one.
fn only(path: &Path, items: BTreeSet<PathBuf>) -> Result<PathBuf> {
    let mut items = items.into_iter();
    match (items.next(), items.next()) {
        (Some(item), None) => Ok(item),
        (None, _) => Err(Error::invalid(path, "no item here")),
        _ => Err(Error::invalid(path, "holds more than one item")),
    }
}

fn warn_lengths(lengths: &[Length]) {
    let clock = |d: Duration| {
        let seconds = (d.as_millis() + 500) / 1000;
        format!("{}:{:02}", seconds / 60, seconds % 60)
    };
    for length in lengths {
        eprintln!(
            "warning: {} is {} long, but should be {}",
            printable(&length.key.0),
            clock(length.file),
            clock(length.entry)
        );
    }
}

/// The library that holds `paths`, and the items in them.
fn find(paths: &[PathBuf]) -> Result<(Library, BTreeSet<PathBuf>)> {
    let library = Library::find(&paths[0], kinds::find)?;
    let mut items = BTreeSet::new();
    for path in paths {
        items.extend(library.items(path)?);
    }
    Ok((library, items))
}

fn warn(plan: &Plan) {
    for name in &plan.unmanaged {
        let path = plan.item.join(name);
        eprintln!("warning: not in the lockfile: {}", show(&path));
    }
    warn_about(&plan.item, &plan.warnings);
}

fn warn_about(item: &Path, warnings: &[String]) {
    for warning in warnings {
        eprintln!("warning: {}: {}", show(item), printable(warning));
    }
}

fn show(path: &Path) -> String {
    printable(&path.to_string_lossy())
}

/// Asks for a line of text. Returns `None` at the end of the input.
fn ask(question: &str) -> Result<Option<String>> {
    if !io::stdin().is_terminal() {
        return Err(Error::Other(
            "can't ask for approval without a terminal, and --yes isn't set"
                .into(),
        ));
    }
    let ask = || {
        print!("{question}");
        io::stdout().flush()?;
        let mut answer = String::new();
        let read = io::stdin().read_line(&mut answer)?;
        Ok((read > 0).then(|| answer.trim().to_owned()))
    };
    ask().map_err(|e| Error::io(Path::new("stdin"), e))
}
