mod core;
mod kinds;

use std::path::{Path, PathBuf};
use std::process::ExitCode;

use clap::{Parser, Subcommand};

use crate::core::{Error, Library, Result, compare, render};

/// Keeps folders of media matching their metadata.
#[derive(Parser)]
#[command(version)]
struct Cli {
    #[command(subcommand)]
    command: Command,
}

#[derive(Subcommand)]
enum Command {
    /// Make an item's files match its lockfile and overrides
    Fix {
        /// Stop after showing the changes
        #[arg(long)]
        dry_run: bool,
        /// The item's folder, or anything inside it
        #[arg(default_value = ".")]
        item: PathBuf,
    },
}

fn main() -> ExitCode {
    let Command::Fix { dry_run, item } = Cli::parse().command;
    match fix(&item, dry_run) {
        Ok(screen) => {
            print!("{screen}");
            ExitCode::SUCCESS
        }
        Err(e) => {
            eprintln!("error: {e}");
            if let Some(help) = e.help() {
                eprintln!("help: {help}");
            }
            ExitCode::FAILURE
        }
    }
}

fn fix(item: &Path, dry_run: bool) -> Result<String> {
    if !dry_run {
        return Err(Error::Other(
            "writing isn't supported yet, only --dry-run".into(),
        ));
    }
    let library = Library::find(item, kinds::find)?;
    let item = library.find_item(item)?;
    let changes = compare(&library, &item)?;
    Ok(render(&item, &changes))
}
