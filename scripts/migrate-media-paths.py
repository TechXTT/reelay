#!/usr/bin/env python3
import argparse
from contextlib import closing
import os
from pathlib import Path, PurePosixPath, PureWindowsPath
import shutil
import sqlite3
import tempfile


PATH_COLUMNS = {
    "series": ("root_folder",),
    "movies": ("root_folder", "imported_path"),
    "episodes": ("imported_path",),
    "grabs": ("content_path",),
    "imports": ("source_path", "dest_path", "replaced_path"),
}


def parse_path(value: str):
    normalized = value.replace("\\", "/")
    path = PureWindowsPath(value) if "\\" in value or PureWindowsPath(value).drive else PurePosixPath(value)
    if not path.is_absolute() or ".." in normalized.split("/"):
        raise ValueError(f"expected an absolute path without traversal: {value!r}")
    return path


def rewrite(value: str, mappings: list[tuple[PureWindowsPath | PurePosixPath, PurePosixPath]]):
    path = parse_path(value)
    for source, target in mappings:
        if type(path) is type(source) and path.is_relative_to(source):
            return str(target.joinpath(*path.relative_to(source).parts))
    for _, target in mappings:
        if isinstance(path, PurePosixPath) and path.is_relative_to(target):
            return value
    raise ValueError(f"no prefix mapping for {value!r}")


def migrate(source: Path, destination: Path, mappings: list[tuple[PureWindowsPath | PurePosixPath, PurePosixPath]]):
    if not source.is_file():
        raise ValueError(f"offline database does not exist: {source}")
    for suffix in ("", "-wal", "-shm"):
        if os.path.lexists(f"{destination}{suffix}"):
            raise ValueError(f"destination already exists: {destination}{suffix}")

    with tempfile.TemporaryDirectory(prefix=".reelay-migrate-", dir=destination.parent) as directory:
        staged = Path(directory) / "source.db"
        output = Path(directory) / "output.db"
        for suffix in ("", "-wal", "-shm"):
            companion = Path(f"{source}{suffix}")
            if companion.is_file():
                shutil.copyfile(companion, Path(f"{staged}{suffix}"))
        with closing(sqlite3.connect(staged.as_uri() + "?mode=ro", uri=True)) as snapshot:
            with closing(sqlite3.connect(output)) as db:
                snapshot.backup(db)
                db.execute("PRAGMA journal_mode=DELETE")
                db.execute("PRAGMA foreign_keys=ON")
                with db:
                    for table, columns in PATH_COLUMNS.items():
                        for column in columns:
                            count = 0
                            for row_id, old in db.execute(f"SELECT id, {column} FROM {table} WHERE {column} <> ''"):
                                try:
                                    new = rewrite(old, mappings)
                                except ValueError as error:
                                    raise ValueError(f"{table}.{column} row {row_id}: {error}") from error
                                if old != new:
                                    db.execute(f"UPDATE {table} SET {column}=? WHERE id=?", (new, row_id))
                                    count += 1
                            print(f"{table}.{column}: {count} paths remapped")
                    if db.execute("PRAGMA integrity_check").fetchall() != [("ok",)]:
                        raise ValueError("SQLite integrity check failed")
                    if db.execute("PRAGMA foreign_key_check").fetchone() is not None:
                        raise ValueError("SQLite foreign key check failed")
                    active = db.execute(
                        "SELECT id, torrent_hash, category, state, content_path FROM grabs "
                        "WHERE state IN ('pending','downloading','completed','importing') ORDER BY id"
                    ).fetchall()
        # Publish only a fully checked copy, and refuse even a racing writer.
        os.chmod(output, 0o600)
        os.link(output, destination)
    print(f"Created {destination}. Reconcile {len(active)} active grabs before enabling automation.")
    for row_id, torrent_hash, category, state, content_path in active:
        print(f"  {row_id} {torrent_hash} {category} {state} {content_path}")


def main():
    parser = argparse.ArgumentParser(description="Remap Reelay paths in a new SQLite copy of an offline backup.")
    parser.add_argument("source", type=Path, help="offline backup of the old DB, with adjacent WAL and SHM if present")
    parser.add_argument("destination", type=Path, help="absent destination on local SSD")
    parser.add_argument("--map", metavar=("OLD", "NEW"), nargs=2, action="append", required=True)
    args = parser.parse_args()
    try:
        mappings = []
        for old, new in args.map:
            source = parse_path(old)
            target = parse_path(new)
            if not isinstance(target, PurePosixPath) or target == PurePosixPath("/"):
                raise ValueError(f"expected a Linux media folder: {new!r}")
            if any(source == defined for defined, _ in mappings):
                raise ValueError(f"duplicate mapping for {old!r}")
            mappings.append((source, target))
        mappings.sort(key=lambda pair: len(pair[0].parts), reverse=True)
        destination = args.destination.parent.resolve() / args.destination.name
        migrate(args.source.resolve(), destination, mappings)
    except (ValueError, OSError, sqlite3.Error) as error:
        parser.exit(1, f"Migration stopped: {error}\n")


if __name__ == "__main__":
    main()
