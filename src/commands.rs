use std::collections::BTreeSet;
use std::io::{self, IsTerminal, Write};
use std::path::{Path, PathBuf};

use crate::core::{
    Cache, Error, Library, Plan, Result, apply, count, init as init_library,
    plan, printable, recover, render,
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

#[derive(clap::Args)]
pub struct Fix {
    /// Stop after showing the changes
    #[arg(long)]
    dry_run: bool,
    /// Make the changes without asking
    #[arg(long, conflicts_with = "dry_run")]
    yes: bool,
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
        if !self.dry_run && !library.kind.can_write() {
            return Err(Error::Other(
                "this kind of library can't be written yet, only --dry-run"
                    .into(),
            ));
        }
        let cache = Cache::open();
        let mut ok = true;
        let mut plans = Vec::new();
        for item in items {
            match self.plan(&library, &cache, item) {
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

        let schema = library.kind.schema();
        for plan in &plans {
            let changes = &plan.changes;
            println!("{}", render(schema, &plan.item, changes, self.all));
        }
        if plans.is_empty() {
            println!("no changes");
            return Ok(ok);
        }
        if plans.len() > 1 {
            let total = plans.iter().map(|p| p.changes.len()).sum();
            let items = count(plans.len(), "item");
            println!("{} to {items}", count(total, "change"));
        }
        if self.dry_run {
            return Ok(ok);
        }
        if !self.yes && !approved()? {
            println!("nothing was changed");
            return Ok(ok);
        }

        let mut fixed = 0;
        for plan in &plans {
            match apply(&library, &cache, plan) {
                Ok(_) => fixed += 1,
                Err(e) => {
                    report(&e);
                    ok = false;
                }
            }
        }
        println!("fixed {}", count(fixed, "item"));
        Ok(ok)
    }

    fn plan(
        &self,
        library: &Library,
        cache: &Cache,
        mut item: PathBuf,
    ) -> Result<Plan> {
        if !self.dry_run {
            let (now_at, finished) = recover(library, &item)?;
            if finished {
                println!("finished interrupted renames: {}", show(&now_at));
            }
            item = now_at;
        }
        plan(library, cache, &item)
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
}

fn show(path: &Path) -> String {
    printable(&path.to_string_lossy())
}

fn approved() -> Result<bool> {
    if !io::stdin().is_terminal() {
        return Err(Error::Other(
            "can't ask for approval without a terminal, and --yes isn't set"
                .into(),
        ));
    }
    let ask = || {
        print!("Make these changes? [y/N] ");
        io::stdout().flush()?;
        let mut answer = String::new();
        io::stdin().read_line(&mut answer)?;
        Ok(matches!(answer.trim(), "y" | "Y" | "yes"))
    };
    ask().map_err(|e| Error::io(Path::new("stdin"), e))
}
