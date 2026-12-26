use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::io::{self, IsTerminal, Write};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::time::Duration;

use crate::core::{
    self, Cache, Change, Claim, Compared, Draft, Error, Input, Length, Library,
    Lost, Plan, Preview, Previews, Problem, Reason, Removal, Result, Source,
    Spool, Steps, apply, chosen_cover, count, init as init_library,
    init_synced, plan, plan_shown, printable, recover, render, render_changes,
    render_masked, render_previews, size,
};
use crate::kinds;

pub fn report(e: &Error) {
    eprintln!("error: {e}");
    if let Some(help) = e.help() {
        eprintln!("help: {help}");
    }
}

pub fn init(kind: Option<&str>, from: Option<&Path>) -> Result<bool> {
    let dir = Path::new(".");
    let path = match (kind, from) {
        (_, Some(from)) => init_synced(dir, from, kinds::find)?,
        (Some(kind), None) => init_library(dir, kind, kinds::find)?,
        (None, None) => unreachable!("clap requires one of them"),
    };
    println!("created {}", path.display());
    let library = Library::find(dir, kinds::find)?;
    if library.sync_from.is_some() && !library.kind.sync_formats().is_empty() {
        println!(
            "files are copied as they are unless `convert` is set in \
             library.toml"
        );
    }
    Ok(true)
}

pub fn status(paths: &[PathBuf]) -> Result<bool> {
    let library = Library::find(&paths[0], kinds::find)?;
    if library.sync_from.is_some() {
        return synced_status(&library, paths);
    }
    let items = items(&library, paths)?;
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
    summarize(items.len(), outdated, failed);
    Ok(failed == 0)
}

fn summarize(items: usize, outdated: usize, failed: usize) {
    let mut summary = count(items, "item");
    if outdated > 0 {
        summary += &format!(", {outdated} out of date");
    }
    if failed > 0 {
        summary += &format!(", {}", count(failed, "error"));
    }
    println!("{summary}");
}

/// What `sync` would do to the items in `paths`, or what was done to their files
/// if the source isn't there.
fn synced_status(library: &Library, paths: &[PathBuf]) -> Result<bool> {
    let mut within = Vec::new();
    for path in paths {
        within.push(library.relative(path)?);
    }
    // An item is also meant by a folder in it.
    let covers = |item: &Path| {
        let mut within = within.iter();
        within.any(|dir| item.starts_with(dir) || dir.starts_with(item))
    };
    let look = core::look(library, &covers, kinds::find)?;
    if look.is_incomplete {
        eprintln!(
            "warning: the last `sync` here was interrupted, so run it again"
        );
    }
    warn_lost(&look.lost, &covers);
    let interrupted = look.interrupted.iter().filter(|path| covers(path));
    let mut outdated =
        interrupted.inspect(|path| warn_interrupted(path)).count();
    look.errors.iter().for_each(report);
    let mut failed = look.errors.len();
    let mut items = look.items.iter().filter(|path| covers(path)).count();
    // Those of items that aren't here yet have no path, and are always shown.
    let mut report_all = |problems: &[Problem]| {
        for Problem { path, error } in problems {
            if path.as_deref().is_none_or(covers) {
                report(error);
                failed += 1;
            }
        }
    };
    match &look.compared {
        Compared::Source(sync) => {
            let steps = sync.steps().filter(|steps| {
                covers(&steps.path) || steps.to.is_some_and(covers)
            });
            let (losses, others): (Vec<_>, Vec<_>) =
                steps.partition(Steps::loses);
            warn_sync(sync, &losses, &covers);
            report_all(&sync.errors);
            for steps in losses.iter().chain(&others) {
                println!("{}", describe(library, steps));
                items += usize::from(!steps.is_update && !steps.is_removed);
            }
            outdated += losses.len() + others.len();
        }
        Compared::Manifests {
            error,
            edits,
            errors,
        } => {
            let from = library.sync_from.as_deref().unwrap_or(Path::new(""));
            eprintln!(
                "warning: only checked for changes made here, since this can't \
                 be compared with the library it is from: {}",
                show(from)
            );
            report_all(errors);
            if let Some(e) = error {
                report(e);
                failed += 1;
            }
            for item in edits {
                let (edited, deleted) = (&item.edited, &item.deleted);
                let undone = undone(edited.len(), deleted.len());
                println!("{}: changes made here ({undone})", show(&item.path));
                show_names("edited here", edited);
                show_names("deleted here", deleted);
            }
            outdated += edits.len();
        }
    }
    summarize(items, outdated, failed);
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
        let question = format!("{question} [y/N] ");
        let answer = self.answer(&question, Answer::No, false)?;
        Ok(answer == Answer::Yes)
    }

    /// Like `given`, but just Enter means `default`, and if `editable` is set,
    /// the user can also ask to edit the overrides first.
    fn answer(
        &self,
        question: &str,
        default: Answer,
        editable: bool,
    ) -> Result<Answer> {
        if self.dry_run {
            return Ok(Answer::No);
        }
        if self.yes {
            return Ok(Answer::Yes);
        }
        let answer = decide(question, default, editable)?;
        if answer == Answer::No {
            println!("nothing was changed");
        }
        Ok(answer)
    }

    /// Whether the user can be asked.
    fn interactive(&self) -> bool {
        !self.dry_run && !self.yes && io::stdin().is_terminal()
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

#[derive(PartialEq)]
enum Answer {
    Yes,
    No,
    Edit,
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
        let library = archive(Path::new("."))?;
        let cover = self.cover.as_deref();
        let editable = self.approval.interactive();
        let cover = cover.map(|path| chosen_cover(&library, path, editable));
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
        let mut draft = match choice {
            Choice::Entry(id) => {
                let entry = source.fetch(&id)?;
                println!("{}\n{}\n", entry.id, printable(&entry.description));
                Draft::matched(&library, source, &input, &entry)?
            }
            Choice::KeepTags => Draft::unmatched(&library, source, &input)?,
        };
        self.review(&library, source, &mut draft)
    }

    /// Shows what the import would do and asks about it, again after each time
    /// that the user edits the overrides.
    fn review(
        &self,
        library: &Library,
        source: &dyn Source,
        draft: &mut Draft,
    ) -> Result<bool> {
        let cache = Cache::open();
        loop {
            let import = match draft.import(library, source, &cache) {
                Ok(import) => import,
                Err(e @ Error::Overridable(_))
                    if self.approval.interactive() =>
                {
                    report(&e);
                    let edit = agreed("Edit the overrides? [Y/n] ")
                        .map_err(|e| keep_edits(draft, e))?;
                    if !edit {
                        return match draft.edited() {
                            Some(text) => Err(Editor::with(text)?.kept()),
                            None => Ok(false),
                        };
                    }
                    edit_draft(library, draft)?;
                    continue;
                }
                Err(e) => return Err(keep_edits(draft, e)),
            };
            self.show(library, &import);
            loop {
                let answer = self
                    .approval
                    .answer("Import this? [Y/n/e] ", Answer::Yes, true)
                    .map_err(|e| keep_edits(draft, e))?;
                match answer {
                    Answer::Yes => {}
                    Answer::No => {
                        if let Some(text) = draft.edited() {
                            Editor::with(text)?.say_kept();
                        }
                        if !self.approval.dry_run && import.chose_cover() {
                            eprintln!(
                                "help: choose another cover with --cover FILE"
                            );
                        }
                        return Ok(true);
                    }
                    Answer::Edit if edit_draft(library, draft)? => break,
                    // The review still holds.
                    Answer::Edit => continue,
                }
                let (item, saved) = import
                    .run(library, source, &cache)
                    .map_err(|e| keep_edits(draft, e))?;
                println!("imported {}", show(&item));
                if saved > 0 {
                    println!("saved {}", size(saved));
                }
                return Ok(true);
            }
        }
    }

    fn show(&self, library: &Library, import: &core::Import) {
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
        for (what, files) in import.conversions(library) {
            println!("{} will be {what}\n", count(files, "file"));
        }
        let mut previews = Previews::new();
        draw(&import.previews(library, &mut previews));
        note_undrawn(&previews);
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

/// Opens an import's overrides in the editor. Returns whether they changed.
fn edit_draft(library: &Library, draft: &mut Draft) -> Result<bool> {
    let text = draft.to_edit(library).map_err(|e| keep_edits(draft, e))?;
    let Some((editor, changed)) =
        edit_text(text, |saved| draft.edit(library, saved))?
    else {
        return Ok(false);
    };
    editor.discard();
    if !changed {
        println!("no changes to the overrides");
    }
    Ok(changed)
}

/// Saves the overrides that the user edited for an import which `error` stops.
fn keep_edits(draft: &Draft, error: Error) -> Error {
    let Some(text) = draft.edited() else {
        return error;
    };
    report(&error);
    Editor::with(text).map_or_else(|e| e, |editor| editor.kept())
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

        let mut previews = Previews::new();
        let plan =
            |saved: &str| edit.plan(&library, &cache, &mut previews, saved);
        let Some((editor, plan)) = edit_text(edit.text.clone(), plan)? else {
            return Ok(false);
        };
        let Some(plan) = plan else {
            println!("no changes");
            editor.discard();
            return Ok(true);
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
                editor.say_kept();
                Ok(true)
            }
            Err(e) => {
                report(&e);
                Err(editor.kept())
            }
        }
    }
}

/// Lets the user edit text until `take` accepts it or they give up. Returns
/// `None` if the editor fails, and otherwise the editor, which still has the
/// text.
fn edit_text<T>(
    mut text: String,
    mut take: impl FnMut(&str) -> Result<T>,
) -> Result<Option<(Editor, T)>> {
    let editor = Editor::new()?;
    let mut refused = false;
    loop {
        let saved = match editor.run(&text) {
            Ok(Some(saved)) => saved,
            Ok(None) if refused => {
                editor.write(&text)?;
                return Err(editor.kept());
            }
            Ok(None) => {
                editor.discard();
                return Ok(None);
            }
            Err(e) => {
                report(&e);
                // Whatever the editor did leave is newer.
                if fs::read(editor.path()).is_err() {
                    editor.write(&text)?;
                }
                return Err(editor.kept());
            }
        };
        match take(&saved) {
            Ok(taken) => return Ok(Some((editor, taken))),
            Err(e) => report(&e),
        }
        if !io::stdin().is_terminal() || !agreed("Edit it again? [Y/n] ")? {
            return Err(editor.kept());
        }
        text = saved;
        refused = true;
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

    /// One whose file holds this text.
    fn with(text: &str) -> Result<Self> {
        let editor = Self::new()?;
        editor.write(text)?;
        Ok(editor)
    }

    fn write(&self, text: &str) -> Result<()> {
        let path = self.path();
        fs::write(&path, text).map_err(|e| Error::io(&path, e))
    }

    fn path(&self) -> PathBuf {
        self.dir.join("overrides.toml")
    }

    /// Returns the text as the user saved it, or reports that the editor failed
    /// and returns `None`.
    fn run(&self, text: &str) -> Result<Option<String>> {
        self.write(text)?;
        let path = self.path();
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
            report(&Error::Other(format!(
                "the editor failed, so nothing was changed: {editor}"
            )));
            return Ok(None);
        }
        let saved = fs::read_to_string(&path);
        saved.map(Some).map_err(|e| Error::io(&path, e))
    }

    fn discard(&self) {
        let _ = fs::remove_dir_all(&self.dir);
    }

    fn say_kept(&self) {
        println!("your edit is kept in {}", self.path().display());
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
                None => library.insert(archive(dir)?),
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

#[derive(clap::Args)]
pub struct Sync {
    #[command(flatten)]
    approval: Approval,
    /// Sync from the library in this folder, only this time
    #[arg(long, value_name = "DIR")]
    from: Option<PathBuf>,
    /// Show the changes to each item that was synced before
    #[arg(long)]
    all: bool,
}

impl Sync {
    pub fn run(&self) -> Result<bool> {
        let library = Library::find(Path::new("."), kinds::find)?;
        let from = self.from.as_deref();
        let dry_run = self.approval.dry_run;
        let mut claim = Claim::take(&library, dry_run)?;
        for path in &claim.finished {
            println!("finished interrupted changes: {}", show(path));
        }
        for path in &claim.interrupted {
            warn_interrupted(path);
        }
        claim.errors.iter().for_each(report);
        let ok = claim.errors.is_empty();
        warn_lost(claim.lost()?, &|_| true);
        let mut sync = core::Sync::plan(claim, from, kinds::find)?;
        let losses: Vec<_> = sync.steps().filter(Steps::loses).collect();
        warn_sync(&sync, &losses, &|_| true);
        sync.errors
            .iter()
            .for_each(|problem| report(&problem.error));
        let ok = ok && sync.errors.is_empty();
        if self.approval.interactive()
            && let Some(question) = about_lost(&sync.lost())
            && decide(&question, Answer::No, false)? == Answer::Yes
        {
            sync.forget_lost()?;
        }
        // What loses something comes first, so that a long review can't hide it.
        let (losses, others): (Vec<_>, Vec<_>) =
            sync.steps().partition(Steps::loses);
        let mut total = Totals::default();
        let mut more = false;
        for steps in losses.iter().chain(&others) {
            let item = Totals::of(steps);
            println!("{}", describe(&library, steps));
            // All of them, if nothing of the item stays.
            let is_whole = steps.is_removed || steps.gives_up.is_some();
            let removed = match is_whole {
                true => &vec![],
                false => &steps.removed,
            };
            for (names, what) in [
                (removed, "remove"),
                (&steps.edited, "edited here"),
                (&steps.deleted, "deleted here"),
            ] {
                show_names(what, names);
            }
            if self.all || !more {
                let mut changes = sync.changes(steps);
                // Those are named above.
                changes.retain(|change| {
                    !matches!(change, Change::File { after: None, .. })
                });
                more = !changes.is_empty();
                if self.all {
                    let schema = library.kind.schema();
                    print!("{}", render_changes(schema, &changes, true).0);
                }
            }
            total.add(item);
        }
        if total.items == 0 {
            println!("no changes");
            return Ok(ok);
        }
        println!("\n{}", total.summary(&library));
        let formats = library.kind.sync_formats();
        if total.copied > 0 && sync.could_convert() && !formats.is_empty() {
            println!(
                "files are copied as they are, because `convert` isn't set in \
                 library.toml"
            );
        }
        let settings = sync.settings();
        if !settings.is_empty() {
            println!("[sync] in library.toml: {}", settings.join(", "));
        }
        let space = sync.space()?.filter(|space| space.needed > 0);
        if let Some(space) = &space {
            println!(
                "needs about {} of space, and {} are free",
                size(space.needed),
                size(space.free)
            );
        }
        if more && !self.all {
            println!("--all shows the changes to each item field by field");
        }
        let mut losing = Vec::new();
        for (n, what) in [(total.gone, "remove"), (total.given_up, "replace")] {
            if n > 0 {
                losing.push(format!("{what} {}", count(n, "item")));
            }
        }
        let others = total.items - total.gone - total.given_up;
        let question = match (&losing.join(", ")[..], others) {
            ("", _) if total.only_copies() => "Copy these files?".into(),
            ("", _) => "Sync these files?".into(),
            (what, 0) => format!("{}?", capitalized(what)),
            (what, _) => format!("{} and sync the others?", capitalized(what)),
        };
        if let Some(space) = space {
            if space.is_short {
                return Err(Error::invalid(
                    &library.root,
                    "its disk doesn't have enough space for this, so nothing \
                     was changed",
                ));
            }
            if space.needed > space.free {
                eprintln!(
                    "warning: the disk may not have enough space. If it gets \
                     full, `sync` stops, and items that are finished stay"
                );
            }
        }
        if self.approval.yes && !dry_run && sync.removes_most() {
            return Err(Error::Other(
                "--yes isn't enough to remove more than half of the items, or \
                 replace all that they hold, so run it without that to be asked"
                    .into(),
            ));
        }
        if !self.approval.given(&question)? {
            return Ok(ok);
        }
        let done = sync.run()?;
        done.errors.iter().for_each(report);
        if done.removed > 0 {
            println!("removed {}", count(done.removed, "item"));
        }
        if done.synced > 0 || done.removed == 0 {
            println!("synced {}", count(done.synced, "item"));
        }
        Ok(ok && done.errors.is_empty())
    }
}

fn warn_interrupted(path: &Path) {
    eprintln!(
        "warning: an earlier run was interrupted while changing it, which the \
         next `sync` finishes: {}",
        show(path)
    );
}

/// Warnings about items that are gone without having been removed.
fn warn_lost(lost: &Lost, covers: &dyn Fn(&Path) -> bool) {
    if lost.is_unsure {
        eprintln!(
            "warning: .jeeves/failed.toml is missing or damaged, so nobody \
             knows whether items were lost here. Nothing can be synced from \
             this library until `sync` has asked about that, which it does \
             without --yes"
        );
    }
    for one in lost.items.iter().filter(|one| covers(&one.path)) {
        eprintln!(
            "warning: its manifest is gone, so nothing can be synced from this \
             library until `sync` makes this item again, or has asked whether \
             to forget it, which it does without --yes: {}",
            show(&one.path)
        );
    }
}

/// The question about items that are lost, if there are any.
fn about_lost(lost: &Lost) -> Option<String> {
    let what = match lost.items.len() {
        _ if lost.is_unsure => "Go on as if no items were lost here?".into(),
        0 => return None,
        n => {
            let them = if n == 1 { "it" } else { "them" };
            for one in &lost.items {
                println!(
                    "{}: lost, and this run can't make it again. If its source \
                     is on a disk that isn't mounted, or has an error, fix that \
                     instead",
                    show(&one.path)
                );
            }
            format!(
                "Forget {}, as if `sync` had removed {them}?",
                count(n, "lost item")
            )
        }
    };
    Some(format!(
        "{what} Libraries that are synced from this one then remove what isn't \
         here [y/N] "
    ))
}

/// Warnings about what isn't synced or removed. Those about one item here are
/// left out unless `covers` returns true for it.
fn warn_sync(
    sync: &core::Sync,
    losses: &[Steps],
    covers: &dyn Fn(&Path) -> bool,
) {
    for text in &sync.useless {
        eprintln!("warning: {}", printable(text));
    }
    for path in &sync.skipped {
        eprintln!(
            "warning: not synced, since it is another library: {}",
            show(path)
        );
    }
    for (path, reason) in sync.kept.iter().filter(|(path, _)| covers(path)) {
        eprintln!("warning: {}: {}", keeping(reason), show(path));
    }
    match &sync.held {
        Some(Reason::Unreadable(dir)) => eprintln!(
            "warning: no items are removed, since this can't be read and \
             could hold one of those that seem to be gone: {}",
            show(dir)
        ),
        Some(Reason::Unknown(item)) => eprintln!(
            "warning: no items are removed, since this one has an error \
             and could be one of those that seem to be gone: {}",
            show(item)
        ),
        _ => {}
    }
    sync.unreadable.iter().for_each(|dir| warn_unreadable(dir));
    for steps in losses.iter().filter(|steps| !steps.others.is_empty()) {
        let names: Vec<_> =
            steps.others.iter().map(|name| printable(name)).collect();
        eprintln!(
            "warning: the folder {} stays, since other files are in it: {}",
            show(&steps.path),
            names.join(", ")
        );
    }
}

/// The line of the review about an item.
fn describe(library: &Library, steps: &Steps) -> String {
    let text = Totals::of(steps).text(library, true);
    format!("{}: {text}", show(&steps.path))
}

fn show_names(what: &str, names: &[impl AsRef<str>]) {
    for name in names {
        println!("  {what}: {}", printable(name.as_ref()));
    }
}

/// How many files were changed here.
fn undone(edited: usize, deleted: usize) -> String {
    let all = [(edited, "edited"), (deleted, "deleted")].into_iter();
    let all = all.filter(|(n, _)| *n > 0);
    all.map(|(n, what)| format!("{n} {what}"))
        .collect::<Vec<_>>()
        .join(", ")
}

fn capitalized(text: &str) -> String {
    let (first, rest) = text.split_at(1);
    first.to_uppercase() + rest
}

/// What a warning says about an item that isn't removed.
fn keeping(reason: &Reason) -> String {
    match reason {
        Reason::EmptyAbove(dir) => format!(
            "kept, since {} is still in the library it is from, but empty, as \
             when a disk isn't mounted. Delete that folder if the item is gone",
            show(dir)
        ),
        Reason::Shared(item) => format!(
            "kept, since {} has an error, and some of the same content",
            show(item)
        ),
        Reason::Stray(dir) => format!(
            "kept, since {} isn't an item, but has some of the same content",
            show(dir)
        ),
        _ => "kept, since its folder is still in the library it is from, but \
              isn't an item any more"
            .into(),
    }
}

/// What `sync` does to one item or all of them, in numbers of files.
#[derive(Default)]
struct Totals {
    items: usize,
    updates: usize,
    /// Items that are removed, and those that get another folder.
    gone: usize,
    /// Those that hold something else afterwards.
    given_up: usize,
    /// How many files the removed ones have, and those that these had.
    lost: usize,
    had: usize,
    moved: usize,
    /// The new one, if this is about one item.
    to: Option<String>,
    removed: usize,
    converted: usize,
    copied: usize,
    retagged: usize,
    renamed: usize,
    /// Names, if this is about one item.
    added: Vec<String>,
    replaced: Vec<String>,
    edited: usize,
    deleted: usize,
    bytes: u64,
}

impl Totals {
    fn of(steps: &Steps) -> Self {
        if steps.is_removed {
            return Totals {
                items: 1,
                gone: 1,
                lost: steps.removed.len(),
                ..Totals::default()
            };
        }
        let names = |names: &[&str]| -> Vec<_> {
            names.iter().map(|name| printable(name)).collect()
        };
        Totals {
            items: 1,
            updates: usize::from(steps.is_update),
            given_up: usize::from(steps.gives_up.is_some()),
            lost: 0,
            had: steps.gives_up.unwrap_or_default(),
            gone: 0,
            moved: usize::from(steps.to.is_some()),
            to: steps.to.map(show),
            removed: match steps.gives_up {
                Some(_) => 0,
                None => steps.removed.len(),
            },
            converted: steps.converted,
            copied: steps.copied,
            retagged: steps.retagged,
            renamed: steps.renamed,
            added: names(&steps.added),
            replaced: names(&steps.replaced),
            edited: steps.edited.len(),
            deleted: steps.deleted.len(),
            bytes: steps.size,
        }
    }

    fn add(&mut self, other: Self) {
        self.items += other.items;
        self.updates += other.updates;
        self.gone += other.gone;
        self.given_up += other.given_up;
        self.lost += other.lost;
        self.had += other.had;
        self.moved += other.moved;
        self.removed += other.removed;
        self.converted += other.converted;
        self.copied += other.copied;
        self.retagged += other.retagged;
        self.renamed += other.renamed;
        self.added.extend(other.added);
        self.replaced.extend(other.replaced);
        self.edited += other.edited;
        self.deleted += other.deleted;
        self.bytes += other.bytes;
    }

    fn only_copies(&self) -> bool {
        self.updates == 0 && self.gone == 0 && self.converted == 0
    }

    /// The steps, starting with what loses something. `named` is for one item.
    fn text(&self, library: &Library, named: bool) -> String {
        let to = library.convert.as_deref().unwrap_or_default();
        let mut steps = Vec::new();
        if self.gone > 0 {
            let what = match named {
                true => "this item".to_owned(),
                false => count(self.gone, "item"),
            };
            let files = count(self.lost, "file");
            steps.push(format!("remove {what} with {files}"));
        }
        if self.given_up > 0 {
            let what = match named {
                true => "this item".to_owned(),
                false => count(self.given_up, "item"),
            };
            let files = count(self.had, "file");
            steps.push(format!("replace all of {what} ({files})"));
        }
        match (self.moved, &self.to) {
            (0, _) => {}
            (_, Some(to)) => steps.push(format!("move to {to}")),
            (n, _) => steps.push(format!("move {}", count(n, "item"))),
        }
        let mut step = |n: usize, before: &str, after: &str| {
            if n > 0 {
                steps.push(format!("{before} {}{after}", count(n, "file")));
            }
        };
        step(self.removed, "remove", "");
        step(self.converted, "convert", &format!(" to {to}"));
        step(self.copied, "copy", "");
        step(self.retagged, "change tags of", "");
        step(self.renamed, "rename", "");
        for (names, what) in [(&self.added, "add"), (&self.replaced, "replace")]
        {
            match names.len() {
                0 => {}
                _ if named => {
                    steps.push(format!("{what} {}", names.join(", ")))
                }
                n => steps.push(format!("{what} {}", count(n, "other file"))),
            }
        }
        let undone = undone(self.edited, self.deleted);
        let steps = steps.join(", ");
        match undone.is_empty() {
            true => steps,
            false => format!("undo changes made here ({undone}): {steps}"),
        }
    }

    fn summary(&self, library: &Library) -> String {
        let (items, bytes) = (count(self.items, "item"), size(self.bytes));
        if self.only_copies() {
            let files = count(self.copied + self.added.len(), "file");
            return format!("{items}, {files}, {bytes}");
        }
        let steps = self.text(library, false);
        match (self.bytes, self.converted) {
            (0, _) => format!("{items}: {steps}"),
            (_, 0) => format!("{items}: {steps}, {bytes}"),
            _ => format!("{items}: {steps}, {bytes} before converting"),
        }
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

/// The library that holds `start`, for commands that a synced one refuses.
fn archive(start: &Path) -> Result<Library> {
    let library = Library::find(start, kinds::find)?;
    if let Some(from) = &library.sync_from {
        let from = from.display();
        return Err(Error::invalid(
            &library.root,
            format!(
                "synced from {from}, so only `sync` and `status` work here"
            ),
        ));
    }
    Ok(library)
}

/// The library that holds `paths`, and the items in them.
fn find(paths: &[PathBuf]) -> Result<(Library, BTreeSet<PathBuf>)> {
    let library = archive(&paths[0])?;
    let items = items(&library, paths)?;
    Ok((library, items))
}

fn items(library: &Library, paths: &[PathBuf]) -> Result<BTreeSet<PathBuf>> {
    let (mut items, mut unreadable) = (BTreeSet::new(), BTreeSet::new());
    let mut unlocked = BTreeSet::new();
    for path in paths {
        let walked = library.items(path)?;
        items.extend(walked.items);
        unlocked.extend(walked.unlocked);
        unreadable.extend(walked.unreadable);
    }
    unreadable.iter().for_each(|dir| warn_unreadable(dir));
    for dir in unlocked {
        eprintln!(
            "warning: left out, since its .jeeves folder has no lock.toml: {}",
            show(&dir)
        );
    }
    Ok(items)
}

fn warn_unreadable(dir: &Path) {
    eprintln!("warning: left out, since it can't be read: {}", show(dir));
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

/// Asks a question whose answer is yes unless the user says otherwise.
fn agreed(question: &str) -> Result<bool> {
    Ok(decide(question, Answer::Yes, false)? == Answer::Yes)
}

/// Asks until the answer is one that is known. Just Enter means `default`, and
/// the end of the input means no.
fn decide(question: &str, default: Answer, editable: bool) -> Result<Answer> {
    loop {
        let Some(answer) = ask(question)? else {
            return Ok(Answer::No);
        };
        match answer.to_lowercase().as_str() {
            "" => return Ok(default),
            "y" | "yes" => return Ok(Answer::Yes),
            "n" | "no" => return Ok(Answer::No),
            "e" | "edit" if editable => return Ok(Answer::Edit),
            _ if editable => println!("answer yes, no, or edit"),
            _ => println!("answer yes or no"),
        }
    }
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
