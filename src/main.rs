mod commands;
mod core;
mod kinds;

use std::path::PathBuf;
use std::process::ExitCode;

use clap::{Parser, Subcommand};

use crate::core::{Error, Result};

/// Keeps folders of media matching their metadata.
#[derive(Parser)]
#[command(version)]
struct Cli {
    /// Run as if started in this folder
    #[arg(short = 'C', value_name = "DIR", global = true)]
    dir: Option<PathBuf>,
    #[command(subcommand)]
    command: Command,
}

#[derive(Subcommand)]
enum Command {
    /// Make the current folder a library
    Init {
        /// What it holds: music
        #[arg(required_unless_present = "from")]
        kind: Option<String>,
        /// Make a synced library of the one in this folder
        #[arg(long, value_name = "DIR", conflicts_with = "kind")]
        from: Option<PathBuf>,
    },
    /// Add a folder of files to the library
    Import(commands::Import),
    /// List items that are out of date or have missing files
    Status {
        /// Folders to look in
        #[arg(default_value = ".")]
        paths: Vec<PathBuf>,
    },
    /// Change an item's overrides in $EDITOR
    Edit(commands::Edit),
    /// Make files match their lockfile and overrides
    Fix(commands::Fix),
    /// Fetch metadata again and show what changed
    Update(commands::Update),
    /// Remove files, their lockfile entries, and their overrides
    Rm(commands::Rm),
    /// Update a synced library from the one it came from
    // Hidden until it is built.
    #[command(hide = true)]
    Sync,
}

fn main() -> ExitCode {
    let cli = Cli::parse();
    match run(cli) {
        Ok(true) => ExitCode::SUCCESS,
        Ok(false) => ExitCode::FAILURE,
        Err(e) => {
            commands::report(&e);
            ExitCode::FAILURE
        }
    }
}

/// Returns whether everything went well. Errors about single items have been
/// reported already.
fn run(cli: Cli) -> Result<bool> {
    if let Some(dir) = cli.dir {
        std::env::set_current_dir(&dir).map_err(|e| Error::io(&dir, e))?;
    }
    match cli.command {
        Command::Init { kind, from } => {
            commands::init(kind.as_deref(), from.as_deref())
        }
        Command::Status { paths } => commands::status(&paths),
        Command::Import(import) => import.run(),
        Command::Edit(edit) => edit.run(),
        Command::Fix(fix) => fix.run(),
        Command::Update(update) => update.run(),
        Command::Rm(rm) => rm.run(),
        Command::Sync => commands::sync(),
    }
}
