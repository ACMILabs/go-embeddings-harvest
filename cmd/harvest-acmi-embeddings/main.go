package main

import (
	"context"
	"encoding/csv"
	"fmt"
	"html"
	"io"
	"log"
	"log/slog"
	net_http "net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sfomuseum/go-blobcache"
	"github.com/sfomuseum/go-blobcache/http"
	sfom_embeddings "github.com/sfomuseum/go-embeddings"
	"github.com/sfomuseum/go-embeddings-harvest"
	"github.com/sfomuseum/go-embeddingsdb/parquet"
	"github.com/sfomuseum/go-flags/flagset"
	"github.com/sfomuseum/go-flags/multi"
	"github.com/tidwall/gjson"
)

var htmlTags = regexp.MustCompile(`<[^>]*>`)

var defaultModels = []string{
	"google/siglip2-so400m-patch16-naflex",
	"google/siglip2-so400m-patch14-384",
	"s2",
}

func main() {

	var embeddings_client_uri string
	var cache_uri string
	var cache_check_lastmod bool

	var works_tsv string
	var admin_url_template string
	var website_url_template string
	var provider string

	var workers int
	var output string
	var verbose bool
	var models multi.MultiCSVString
	var admin_headers multi.MultiString

	fs := flagset.NewFlagSet("acmi")

	fs.StringVar(&works_tsv, "works-tsv", "../acmi-api/app/tsv/works.tsv", "The path to ACMI API works.tsv.")
	fs.StringVar(&admin_url_template, "admin-url-template", "https://admin.acmi.net.au/xos/works/{id}/", "A URL template for fetching ACMI work JSON. The strings {id} and {slug} will be replaced.")
	fs.StringVar(&website_url_template, "website-url-template", "https://www.acmi.net.au/works/{id}--{slug}/", "A URL template for ACMI public work URLs. The strings {id} and {slug} will be replaced.")
	fs.StringVar(&provider, "provider", "acmi", "The name of the provider to assign to each embeddings record.")

	fs.IntVar(&workers, "workers", 5, "The number of workers to use to fetch images (and derive embeddings) concurrently")
	fs.Var(&models, "model", "One or more models to derive embeddings for. This may also be a comma-separated list. If empty, the ACMI/SigLIP2/MobileCLIP defaults are used.")
	fs.Var(&admin_headers, "admin-header", "Zero or more HTTP headers to send to the ACMI admin API, formatted as 'Header-Name: value'.")

	fs.StringVar(&cache_uri, "cache-uri", "null://", "A register gocloud.dev/blob.Bucket URI to use for caching API responses and images. If null:// then no objects will be cached.")
	fs.BoolVar(&cache_check_lastmod, "cache-check-lastmod", false, "A boolean value to indicate whether the last modified date of an object to harvest should be compared against the local cache.")

	fs.StringVar(&output, "output", "-", "The path where Parquet-encoded data should be written. If \"-\" then data will be written to STDOUT.")
	fs.StringVar(&embeddings_client_uri, "embeddings-client-uri", "mobileclip://?client-uri=grpc://localhost:8080", "A registered sfomuseum/go-embeddingsdb/client.Client URI.")
	fs.BoolVar(&verbose, "verbose", false, "Enable verbose (debug) logging.")

	fs.Usage = func() {
		fmt.Fprintf(os.Stderr, "Generate Parquet-encoded embeddings from ACMI works TSV data and ACMI work thumbnails.\n")
		fmt.Fprintf(os.Stderr, "Usage:\n\t%s [options]", os.Args[0])
		fmt.Fprintf(os.Stderr, "Valid options are:\n")
		fs.PrintDefaults()
	}

	flagset.Parse(fs)

	if verbose {
		slog.SetLogLoggerLevel(slog.LevelDebug)
		slog.Debug("Verbose logging enabled")
	}

	if len(models) == 0 {
		models = append(models, defaultModels...)
	}

	if workers < 1 {
		log.Fatal("Workers must be greater than zero")
	}

	ctx := context.Background()

	emb_cl, err := sfom_embeddings.NewEmbedder32(ctx, embeddings_client_uri)

	if err != nil {
		log.Fatalf("Failed to create embeddings client, %v", err)
	}

	blob_c, err := blobcache.NewBlobCache(ctx, cache_uri)

	if err != nil {
		log.Fatalf("Failed to create blob cache, %v", err)
	}

	defer blob_c.Close()

	image_http_cl := http.NewClient()
	admin_http_cl := http.NewClient()
	admin_api_headers := make(net_http.Header)

	for _, raw_header := range admin_headers {

		k, v, ok := strings.Cut(raw_header, ":")

		if !ok {
			log.Fatalf("Invalid -admin-header value %q, expected 'Header-Name: value'", raw_header)
		}

		admin_api_headers.Set(strings.TrimSpace(k), strings.TrimSpace(v))
	}

	if len(admin_api_headers) > 0 {
		admin_http_cl.Transport = &headerTransport{
			headers: admin_api_headers,
			next:    admin_http_cl.Transport,
		}
	}

	admin_cache_opts := &http.GetWithCacheOptions{
		CheckLastModTime: cache_check_lastmod,
		Client:           admin_http_cl,
		BlobCache:        blob_c,
	}

	image_cache_opts := &http.GetWithCacheOptions{
		CheckLastModTime: cache_check_lastmod,
		Client:           image_http_cl,
		BlobCache:        blob_c,
	}

	wr, err := parquet.NewWriter(ctx, output)

	if err != nil {
		log.Fatalf("Failed to create new writer, %v", err)
	}

	works_r, err := newTSVReaderFromPath(works_tsv)

	if err != nil {
		log.Fatalf("Failed to create TSV reader for works, %v", err)
	}

	defer works_r.Close()

	var count int64
	done_ch := make(chan bool)

	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()

	go func() {
		for {
			select {
			case <-done_ch:
				return
			case <-ticker.C:
				slog.Info("Processed rows", "count", atomic.LoadInt64(&count))
			}
		}
	}()

	throttle := make(chan bool, workers)

	for i := 0; i < workers; i++ {
		throttle <- true
	}

	wg := new(sync.WaitGroup)

	for row, err := range works_r.Iterate() {

		if err != nil {
			log.Fatalf("Works iterator yielded an error, %v", err)
		}

		<-throttle

		wg.Go(func() {

			defer func() {
				throttle <- true
			}()

			atomic.AddInt64(&count, 1)

			subject_id := row["id"]
			slug := row["slug"]

			logger := slog.Default()
			logger = logger.With("subject", subject_id)

			if subject_id == "" {
				logger.Error("No work ID")
				return
			}

			admin_url := expandURLTemplate(admin_url_template, subject_id, slug)
			subject_url := expandURLTemplate(website_url_template, subject_id, slug)

			logger.Debug("Fetch work JSON", "url", admin_url)

			work_body, err := http.GetBytesWithCacheAndOptions(ctx, admin_cache_opts, admin_url)

			if err != nil {
				logger.Error("Failed to retrieve work JSON", "url", admin_url, "error", err)
				return
			}

			im_url_rsp := gjson.GetBytes(work_body, "thumbnail.image_url")

			if !im_url_rsp.Exists() || im_url_rsp.String() == "" {
				logger.Debug("No thumbnail image URL")
				return
			}

			im_url := im_url_rsp.String()
			depiction_id := gjson.GetBytes(work_body, "thumbnail.id").String()

			if depiction_id == "" {
				depiction_id = im_url
			}

			logger.Debug("Fetch image", "url", im_url)

			im_body, err := http.GetBytesWithCacheAndOptions(ctx, image_cache_opts, im_url)

			if err != nil {
				logger.Error("Failed to retrieve image", "url", im_url, "error", err)
				return
			}

			attrs := map[string]string{
				"type":                    "image",
				"preview":                 im_url,
				"subject_url":             subject_url,
				"subject_title":           cleanHTML(row["title"]),
				"subject_creditline":      cleanHTML(row["credit_line"]),
				"subject_creator_credit":  cleanHTML(row["creator_credit"]),
				"subject_headline_credit": cleanHTML(row["headline_credit"]),
				"subject_type":            row["type"],
				"subject_record_type":     row["record_type"],
				"subject_slug":            slug,
				"subject_acmi_id":         row["acmi_id"],
				"provider_name":           "ACMI",
				"provider_url":            "https://www.acmi.net.au/",
			}

			derive_opts := &harvest.DeriveEmbeddingsRecordsOptions{
				Provider:    provider,
				DepictionId: depiction_id,
				SubjectId:   subject_id,
				Attributes:  attrs,
				Models:      models,
				Body:        im_body,
			}

			records, err := harvest.DeriveEmbeddingsRecords(ctx, emb_cl, derive_opts)

			if err != nil {
				logger.Error("Failed to derive embeddings records", "error", err)
				return
			}

			if len(records) == 0 {
				logger.Warn("Failed to derive embeddings")
				return
			}

			_, err = wr.Write(records)

			if err != nil {
				logger.Error("Failed to write records buffer", "url", im_url, "error", err)
				return
			}

			logger.Debug("Wrote embeddings for ACMI work image", "url", im_url)
		})

	}

	wg.Wait()
	close(done_ch)

	err = wr.Close()

	if err != nil {
		log.Fatalf("Failed to close after writing, %v", err)
	}
}

type TSVReader struct {
	file       *os.File
	csvReader  *csv.Reader
	fieldnames []string
}

func newTSVReaderFromPath(path string) (*TSVReader, error) {

	r, err := os.Open(path)

	if err != nil {
		return nil, err
	}

	csv_r := csv.NewReader(r)
	csv_r.Comma = '\t'
	csv_r.FieldsPerRecord = -1
	csv_r.LazyQuotes = true

	fieldnames, err := csv_r.Read()

	if err != nil {
		r.Close()
		return nil, err
	}

	return &TSVReader{
		file:       r,
		csvReader:  csv_r,
		fieldnames: fieldnames,
	}, nil
}

func (r TSVReader) Close() error {
	return r.file.Close()
}

func (r TSVReader) Read() (map[string]string, error) {

	row, err := r.csvReader.Read()

	if err != nil {
		return nil, err
	}

	dict := make(map[string]string)

	for i, value := range row {

		if i >= len(r.fieldnames) {
			break
		}

		key := r.fieldnames[i]
		dict[key] = value
	}

	return dict, nil
}

func (r TSVReader) Iterate() func(func(map[string]string, error) bool) {

	return func(yield func(map[string]string, error) bool) {

		for {

			dict, err := r.Read()

			if err == io.EOF {
				break
			}

			if !yield(dict, err) {
				return
			}
		}
	}
}

func expandURLTemplate(t string, id string, slug string) string {

	repl := strings.NewReplacer(
		"{id}", url.PathEscape(id),
		"{slug}", url.PathEscape(slug),
		"{ID}", url.PathEscape(id),
		"{SLUG}", url.PathEscape(slug),
	)

	return repl.Replace(t)
}

func cleanHTML(s string) string {

	s = htmlTags.ReplaceAllString(s, " ")
	s = html.UnescapeString(s)

	return strings.Join(strings.Fields(s), " ")
}

type headerTransport struct {
	headers net_http.Header
	next    net_http.RoundTripper
}

func (tr *headerTransport) RoundTrip(req *net_http.Request) (*net_http.Response, error) {

	req2 := req.Clone(req.Context())

	for k, values := range tr.headers {
		for _, v := range values {
			req2.Header.Add(k, v)
		}
	}

	return tr.next.RoundTrip(req2)
}
