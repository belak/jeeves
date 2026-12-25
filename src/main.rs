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
        kind: String,
    },
    /// List items that are out of date or have missing files
    Status {
        /// Folders to look in
        #[arg(default_value = ".")]
        paths: Vec<PathBuf>,
    },
    /// Make files match their lockfile and overrides
    Fix(commands::Fix),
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
        Command::Init { kind } => commands::init(&kind),
        Command::Status { paths } => commands::status(&paths),
        Command::Fix(fix) => fix.run(),
    }
}
