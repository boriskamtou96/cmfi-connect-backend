// Command import-hymn-audio gives the hymns of a book their recordings: the
// files of a folder named after the hymn numbers (1.m4a, 2.mp3…), saved to the
// media storage (MEDIA_DIR or the bucket, S3_*) like the teachings' sounds.
// The book then gets a new version, and the apps download it again.
//
//	go run ./cmd/import-hymn-audio -book chants-edification-1 dir/            // the hymns without a recording
//	go run ./cmd/import-hymn-audio -book chants-edification-1 -replace dir/   // also the ones that have one
//	go run ./cmd/import-hymn-audio -book chants-edification-1 -dry-run dir/   // only check the files
//	go run ./cmd/import-hymn-audio -book chants-edification-1 -remove 3       // takes the recording of hymn 3 away
//	go run ./cmd/import-hymn-audio -book christ-the-victor -credits credits.tsv dir/
//
// credits.tsv gives the credit a licence asks for (CC BY): one line per hymn,
// "number<TAB>text<TAB>link", shown as it is under the hymn. The recordings
// without a line have no credit.
//
// The files are sent as they are: encode them for music first (AAC stereo,
// the index at the start so the phones play while downloading), e.g.
// ffmpeg -i in.mp3 -vn -c:a aac -b:a 96k -movflags +faststart 1.m4a
package main

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/boriskamtou96/cmfi-connect-backend/internal/db"
	dbs "github.com/boriskamtou96/cmfi-connect-backend/internal/db/sqlc"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/media"
	"github.com/boriskamtou96/cmfi-connect-backend/internal/utils"
)

// recording is a file of the folder, checked, for the hymn [number].
type recording struct {
	number  int32
	path    string
	data    []byte
	info    media.Info
	seconds int32
	credit  credit
}

// credit is who to credit for a recording, and the page a tap opens.
type credit struct {
	text string
	url  string
}

func main() {
	code := flag.String("book", "", "the code of the book (chants-edification-1)")
	replace := flag.Bool("replace", false, "also replace the recordings the hymns already have")
	dryRun := flag.Bool("dry-run", false, "check the files without writing anything")
	remove := flag.Int("remove", 0, "take the recording of this hymn away, instead of importing")
	creditsFile := flag.String("credits", "", "a TSV file: number, credit, link (for the CC BY recordings)")
	ffprobe := flag.String("ffprobe", "ffprobe", "the ffprobe program, to read how long each file lasts")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: import-hymn-audio -book code [-replace] [-dry-run] [-credits file.tsv] folder")
		fmt.Fprintln(os.Stderr, "       import-hymn-audio -book code -remove number")
		flag.PrintDefaults()
	}
	flag.Parse()
	if *code == "" || (*remove == 0 && flag.NArg() != 1) || (*remove != 0 && (flag.NArg() != 0 || *creditsFile != "")) {
		flag.Usage()
		os.Exit(2)
	}

	var recordings []recording
	if *remove == 0 {
		var err error
		recordings, err = readFolder(flag.Arg(0), *ffprobe)
		if err != nil {
			log.Fatal(err)
		}
		if *creditsFile != "" {
			if err := giveCredits(recordings, *creditsFile); err != nil {
				log.Fatal(err)
			}
		}
		for _, r := range recordings {
			fmt.Printf("%d: %s, %s, %d:%02d, %.1f MB\n", r.number, filepath.Base(r.path), r.info.ContentType,
				r.seconds/60, r.seconds%60, float64(len(r.data))/(1<<20))
			if r.credit.text != "" {
				fmt.Printf("   credit: %s (%s)\n", r.credit.text, r.credit.url)
			}
		}
		if *dryRun {
			fmt.Println("dry run: nothing written")
			return
		}
	}

	cfg, err := utils.LoadConfig()
	if err != nil {
		log.Fatalf("failed to load config: %v", err)
	}
	conn := db.New(cfg.DB)
	defer conn.Close()
	store := dbs.NewSQLStore(conn)
	ctx := context.Background()

	book, err := store.GetHymnBookByCode(ctx, *code)
	if err != nil {
		log.Fatalf("book %s: %v", *code, err)
	}

	if *remove != 0 {
		changed, err := store.SetHymnAudio(ctx, dbs.SetHymnAudioParams{BookID: book.ID, Number: int32(*remove)})
		if err != nil {
			log.Fatal(err)
		}
		if changed == 0 {
			fmt.Printf("%d: no recording (or no such hymn), nothing changed\n", *remove)
			return
		}
		touch(ctx, store, book)
		// the file stays in the storage: an app that kept the book may still read it
		fmt.Printf("%d: recording taken away\n", *remove)
		return
	}

	files, err := media.NewStore(cfg.Media.Dir, cfg.Media.S3())
	if err != nil {
		log.Fatal(err)
	}

	changed := 0
	for _, r := range recordings {
		current, err := store.GetHymnAudioID(ctx, dbs.GetHymnAudioIDParams{BookID: book.ID, Number: r.number})
		if errors.Is(err, sql.ErrNoRows) {
			log.Fatalf("%d: no such hymn in %s", r.number, book.Code)
		}
		if err != nil {
			log.Fatal(err)
		}
		if current.Valid && !*replace {
			fmt.Printf("%d: already has a recording, kept (-replace to change it)\n", r.number)
			continue
		}

		key := media.NewKey(r.info.Ext)
		if err := files.Save(key, r.data); err != nil {
			log.Fatalf("%d: %v", r.number, err)
		}
		row, err := store.CreateMedia(ctx, dbs.CreateMediaParams{
			Key:         key,
			ContentType: r.info.ContentType,
			SizeBytes:   int64(len(r.data)),
		})
		if err != nil {
			_ = files.Delete(key)
			log.Fatalf("%d: %v", r.number, err)
		}
		rows, err := store.SetHymnAudio(ctx, dbs.SetHymnAudioParams{
			AudioID:        sql.NullInt64{Int64: row.ID, Valid: true},
			AudioSeconds:   r.seconds,
			AudioCredit:    r.credit.text,
			AudioCreditUrl: r.credit.url,
			BookID:         book.ID,
			Number:         r.number,
		})
		if err != nil {
			log.Fatalf("%d: %v", r.number, err)
		}
		changed += int(rows)
		fmt.Printf("%d: recording saved (media %d)\n", r.number, row.ID)
	}

	if changed == 0 {
		fmt.Printf("%s: unchanged\n", book.Code)
		return
	}
	touch(ctx, store, book)
	fmt.Printf("%s: %d recordings, new version\n", book.Code, changed)
}

// touch gives the book a new version: the apps download it again.
func touch(ctx context.Context, store *dbs.SQLStore, book dbs.HymnBook) {
	if err := store.TouchHymnBook(ctx, book.ID); err != nil {
		log.Fatal(err)
	}
}

// readFolder reads the recordings of [dir]: the files named after a hymn
// number, each an MP3 or an M4A, with how long it lasts. Other files are an
// error, so that a misnamed one is not forgotten.
func readFolder(dir, ffprobe string) ([]recording, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	seen := map[int32]string{}
	var recordings []recording
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || strings.HasPrefix(name, ".") {
			continue
		}
		number, err := strconv.ParseInt(strings.TrimSuffix(name, filepath.Ext(name)), 10, 32)
		if err != nil || number < 1 {
			return nil, fmt.Errorf("%s: name the file after its hymn (1.m4a, 12.mp3)", name)
		}
		if other, ok := seen[int32(number)]; ok {
			return nil, fmt.Errorf("%s and %s: two recordings for hymn %d", other, name, number)
		}
		seen[int32(number)] = name

		path := filepath.Join(dir, name)
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if len(data) > media.MaxAudioSize {
			return nil, fmt.Errorf("%s: %d MB at most", name, media.MaxAudioSize>>20)
		}
		info, err := media.InspectAudio(data, name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		seconds, err := duration(ffprobe, path)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		recordings = append(recordings, recording{
			number: int32(number), path: path, data: data, info: info, seconds: seconds,
		})
	}
	if len(recordings) == 0 {
		return nil, fmt.Errorf("%s: no recording", dir)
	}
	sort.Slice(recordings, func(i, j int) bool { return recordings[i].number < recordings[j].number })
	return recordings, nil
}

// duration is how long the file at [path] lasts, in whole seconds (rounded).
func duration(ffprobe, path string) (int32, error) {
	out, err := exec.Command(ffprobe, "-v", "error", "-show_entries", "format=duration",
		"-of", "default=noprint_wrappers=1:nokey=1", path).Output()
	if err != nil {
		return 0, fmt.Errorf("ffprobe: %w", err)
	}
	seconds, err := strconv.ParseFloat(strings.TrimSpace(string(out)), 64)
	if err != nil || seconds <= 0 {
		return 0, fmt.Errorf("ffprobe: no duration in %q", strings.TrimSpace(string(out)))
	}
	return int32(math.Round(seconds)), nil
}

// giveCredits reads [path], "number<TAB>text<TAB>link" per line (blank lines
// and lines starting with # left out), and gives each recording its credit.
// A line for a hymn without a file in the folder is an error, like a credit
// without a text, or a link that is not a web address.
func giveCredits(recordings []recording, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	byNumber := map[int32]*recording{}
	for i := range recordings {
		byNumber[recordings[i].number] = &recordings[i]
	}
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(line, "\t")
		if len(fields) < 2 || len(fields) > 3 {
			return fmt.Errorf("%s:%d: number<TAB>credit<TAB>link", path, i+1)
		}
		number, err := strconv.ParseInt(strings.TrimSpace(fields[0]), 10, 32)
		if err != nil {
			return fmt.Errorf("%s:%d: %q is not a hymn number", path, i+1, fields[0])
		}
		r, ok := byNumber[int32(number)]
		if !ok {
			return fmt.Errorf("%s:%d: no recording for hymn %d in the folder", path, i+1, number)
		}
		c := credit{text: strings.TrimSpace(fields[1])}
		if len(fields) == 3 {
			c.url = strings.TrimSpace(fields[2])
		}
		if c.text == "" {
			return fmt.Errorf("%s:%d: the credit of hymn %d is empty", path, i+1, number)
		}
		if c.url != "" && !strings.HasPrefix(c.url, "https://") && !strings.HasPrefix(c.url, "http://") {
			return fmt.Errorf("%s:%d: %q is not a web address", path, i+1, c.url)
		}
		r.credit = c
	}
	return nil
}
