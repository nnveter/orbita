package main

// Stages of a chain that need no device: a request over HTTP, the consent of
// a person and a chain inside a chain; and running one stage of a chain by
// itself.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

/* A request over HTTP */

// HTTPSpec is sent by Main. {NAME} in the headers and the body stands for
// the secret Secrets names.
type HTTPSpec struct {
	Method  string            `json:"method,omitempty"` // GET without a body, else POST
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers,omitempty"`
	Body    string            `json:"body,omitempty"`
	Secrets map[string]string `json:"secrets,omitempty"`
	To      string            `json:"to,omitempty"` // save the answer as a file
	Timeout int               `json:"timeout,omitempty"`
	Retries int               `json:"retries,omitempty"`
	// AnyStatus: the stage succeeds whatever the answer; its status decides
	// later.
	AnyStatus bool `json:"any_status,omitempty"`
}

var httpMethods = []string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE"}

func (h HTTPSpec) method() string {
	switch {
	case h.Method != "":
		return h.Method
	case h.Body != "":
		return "POST"
	}
	return "GET"
}

func (h HTTPSpec) check(at string, add func(field, text string)) {
	if !slices.Contains(httpMethods, h.method()) {
		add(at+".method", "метод — "+strings.Join(httpMethods, ", "))
	}
	if !hasPlaceholder(h.URL) {
		if u, err := url.Parse(h.URL); err != nil || u.Host == "" || u.Scheme != "https" && u.Scheme != "http" {
			add(at+".url", "укажите адрес вида https://example.org/api")
		}
	}
	for _, k := range slices.Sorted(maps.Keys(h.Headers)) {
		if !httpHeader.MatchString(k) || strings.ContainsAny(h.Headers[k], "\r\n\x00") {
			add(at+".headers."+k, "некорректный заголовок")
		}
	}
	for _, k := range slices.Sorted(maps.Keys(h.Secrets)) {
		if !envName.MatchString(k) {
			add(at+".secrets."+k, "имя — латинские буквы, цифры и _")
		} else if mark := "{" + k + "}"; !strings.Contains(h.Body, mark) && !slices.ContainsFunc(slices.Collect(maps.Values(h.Headers)), func(v string) bool { return strings.Contains(v, mark) }) {
			add(at+".secrets."+k, "секрет не используется: укажите "+mark+" в заголовке или теле запроса")
		}
	}
	if h.Timeout < 0 || h.Timeout > 600 {
		add(at+".timeout", "время ожидания — до 600 секунд")
	}
	if h.Retries < 0 || h.Retries > 10 {
		add(at+".retries", "повторов — до 10")
	}
}

var httpHeader = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,100}$")

// openAddress finds a request with secrets whose server a parameter or an
// earlier stage would choose: they could send the secrets anywhere.
func openAddress(tree *yaml.Node) *specError {
	for i, s := range items(child(tree, "stages")) {
		h := child(s, "http")
		u := child(h, "url")
		if u == nil || len(childItems(child(h, "secrets"))) == 0 {
			continue
		}
		_, rest, ok := strings.Cut(u.Value, "://")
		host, _, full := strings.Cut(rest, "/")
		if !ok || strings.Contains(host, "${{") || !full && strings.Contains(rest, "${{") {
			return &specError{u.Line, fmt.Sprintf("stages[%d].http.url", i), "запрос передаёт секрет, поэтому адрес сервера указывается без подстановок"}
		}
	}
	return nil
}

// requestClient follows redirects only within a server: headers may carry a
// secret.
func requestClient(owner, target string) *http.Client {
	c := *notifier(owner, target)
	c.Timeout = 0 // the context has it
	c.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 {
			return errors.New("слишком много перенаправлений")
		}
		if req.URL.Host != via[0].URL.Host || via[0].URL.Scheme == "https" && req.URL.Scheme != "https" {
			return http.ErrUseLastResponse
		}
		return nil
	}
	return &c
}

// stageHTTP is called with q locked and unlocks it.
func (q *queue) stageHTTP(run ChainRun, l *launch, s Stage, finish func(func(*StageRun)) error) error {
	h := *s.HTTP
	// What a program printed ends with a new line, which neither an address
	// nor a header may have.
	line := strings.NewReplacer("\r", "", "\n", "")
	h.URL, h.Headers = strings.TrimSpace(line.Replace(h.URL)), maps.Clone(h.Headers)
	for k, v := range h.Headers {
		h.Headers[k] = strings.TrimSpace(line.Replace(v))
	}
	once := !slices.Contains([]string{"GET", "HEAD"}, h.method())
	if x := run.stage(s.ID); once && x.State == "running" {
		q.Unlock()
		return errors.New("Main был перезапущен во время запроса, поэтому неизвестно, выполнен ли он. Проверьте результат и повторите этап при необходимости")
	}
	replace := []string{}
	for name, ref := range h.Secrets {
		who := l.author
		ref, mine := strings.CutPrefix(ref, runnerSecret)
		if mine {
			who = l.owner
		}
		sec := q.secretFor(ref, who)
		if ref == "" || sec == nil {
			q.Unlock()
			return errors.New("секрет «" + clip(ref, 64) + "» не найден или недоступен")
		}
		replace = append(replace, "{"+name+"}", q.seal.open(sec.Value))
	}
	// Remembered first: after a restart it must not be sent twice.
	err := q.updateChain(run.ID, func(c *ChainRun) {
		if x := c.stage(s.ID); x != nil && !x.over() {
			x.State, x.Started, x.Note = "running", time.Now().Unix(), "запрос отправлен, ожидается ответ"
		}
	})
	q.Unlock()
	if err != nil {
		return err
	}
	status, body, files, err := q.request(run, h, strings.NewReplacer(replace...))
	if err != nil {
		return err
	}
	q.Lock()
	defer q.Unlock()
	return finish(func(x *StageRun) {
		x.setOutput(strings.ToValidUTF8(string(body), "?"))
		x.Status, x.Files = status, files
		if len(files) > 0 {
			x.Folder = parentOf(strings.Trim(strings.TrimPrefix(h.To, "folder:"), "/"))
		}
	})
}

const maxAnswer = 1 << 30

// request sends one and tries again as the stage allows.
func (q *queue) request(run ChainRun, h HTTPSpec, secrets *strings.Replacer) (status int, body []byte, files []OutputFile, err error) {
	limit := h.Timeout
	if limit == 0 {
		limit = 30
	}
	hide := func(err error) error { // the address may say too much
		var u *url.Error
		if errors.As(err, &u) {
			err = u.Err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return fmt.Errorf("сервер не ответил за %d с", limit)
		}
		return fmt.Errorf("запрос не выполнен: %w", err)
	}
	try := func() (again bool) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Duration(limit)*time.Second)
		defer cancel()
		req, e := http.NewRequestWithContext(ctx, h.method(), h.URL, strings.NewReader(secrets.Replace(h.Body)))
		if e != nil || req.URL.Host == "" {
			err = errors.New("некорректный адрес запроса")
			return false
		}
		req.Header.Set("User-Agent", "Orbita")
		if h.Body != "" {
			req.Header.Set("Content-Type", "text/plain; charset=utf-8")
			if json.Valid([]byte(h.Body)) {
				req.Header.Set("Content-Type", "application/json")
			}
		}
		for k, v := range h.Headers {
			req.Header.Set(k, secrets.Replace(v))
		}
		resp, e := requestClient(run.Owner, h.URL).Do(req)
		if e != nil {
			err = hide(e)
			return true
		}
		defer resp.Body.Close()
		status = resp.StatusCode
		good := status >= 200 && status < 300 || h.AnyStatus
		if good && h.To != "" {
			name, ok := cleanStorePath(strings.TrimPrefix(h.To, "folder:"))
			if !ok || name == "" {
				err = errors.New("некорректный путь " + clipName(h.To, 100))
				return false
			}
			f, e := q.storeStream(run.Owner, name, io.LimitReader(resp.Body, maxAnswer), max(0, resp.ContentLength))
			if e != nil {
				err = hide(e)
				return false
			}
			body, files, err = []byte(path.Base(name)), []OutputFile{{Name: path.Base(name), File: f.ID, Size: f.Size}}, nil
			return false
		}
		body, e = io.ReadAll(io.LimitReader(resp.Body, maxStageOutput+1))
		if e != nil {
			err = hide(e)
			return true
		}
		if err = nil; !good {
			err = fmt.Errorf("сервер ответил %d %s", status, http.StatusText(status))
			if text := strings.TrimSpace(strings.ToValidUTF8(string(bytes.TrimSpace(body)), "?")); text != "" {
				err = fmt.Errorf("%w: %s", err, clip(text, 300))
			}
			return status >= 500 || status == 429
		}
		return false
	}
	for n := 0; try() && n < h.Retries; n++ {
		time.Sleep(min(time.Duration(1<<n)*time.Second, 30*time.Second))
	}
	return
}

/* The consent of a person */

// ConfirmSpec stops a chain until someone decides. Declined, only stages
// after its way "no" go on.
type ConfirmSpec struct {
	Text    string `json:"text,omitempty"`
	Timeout int    `json:"timeout,omitempty"` // seconds, 0: any time
	// Otherwise is the decision when the time is over: no or yes.
	Otherwise string `json:"otherwise,omitempty"`
	Notify    string `json:"notify,omitempty"`
}

func (c ConfirmSpec) check(at string, add func(field, text string)) {
	if len(c.Text) > 4000 {
		add(at+".text", "вопрос — до 4000 символов")
	}
	if c.Timeout < 0 || c.Timeout > 366*86400 {
		add(at+".timeout", "время ожидания — до года, в секундах")
	}
	if c.Otherwise != "" && c.Otherwise != "yes" && c.Otherwise != "no" {
		add(at+".otherwise", "решение по истечении времени — yes или no")
	}
}

// brokenLine is where the new line of an output breaks a question in the
// middle of a sentence.
var brokenLine = regexp.MustCompile(`\r?\n([»”"'.,;:!?)])`)

func (c *ConfirmSpec) late(now time.Time) func(*StageRun) {
	return func(x *StageRun) {
		x.State, x.Finished, x.Branch, x.Note = "done", now.Unix(), "no", "время ожидания истекло"
		if c != nil && c.Otherwise == "yes" {
			x.Branch = "yes"
		}
		x.Output = x.Branch
	}
}

// askPeople is called with q locked.
func (q *queue) askPeople(run ChainRun, s Stage, attempt int) error {
	if run.stage(s.ID).State == "running" {
		return nil
	}
	c, now := *s.Confirm, time.Now().Unix()
	err := q.updateChain(run.ID, func(r *ChainRun) {
		x := r.stage(s.ID)
		x.State, x.Started, x.Attempt, x.Note = "running", now, attempt, "ожидает решения"
		x.Ask = clipName(brokenLine.ReplaceAllString(c.Text, "$1"), 4000)
		if c.Timeout > 0 {
			x.Until = now + int64(c.Timeout)
		}
	})
	if err != nil {
		return err
	}
	to := c.Notify
	if to == "" {
		to = run.Notify
	}
	if to == "" && run.Owner == "" {
		to = q.Settings.Notify
	}
	if to != "" {
		text := "требуется решение: «" + s.title() + "»"
		if c.Text != "" {
			text += ". " + c.Text
		}
		q.tellSafely(Project{Name: run.Name, Notify: to, Owner: run.Owner}, "chain-confirm", clipName(text, 3500))
	}
	return nil
}

// answerStage takes a decision. Called with q locked.
func (q *queue) answerStage(id, stage, answer, note string, owner *string, user string, now time.Time) error {
	c := q.chain(id)
	if c == nil || owner != nil && c.Owner != *owner {
		return bad("Запуск цепочки не найден")
	}
	s := c.stage(stage)
	if s == nil || s.Kind != "confirm" {
		return bad("Этап подтверждения не найден")
	}
	if c.State != "running" || s.State != "running" {
		return bad("Решение уже принято или больше не требуется")
	}
	if answer != "yes" && answer != "no" {
		return bad("Решение — yes или no")
	}
	by := q.nameOf(user)
	if user == "" {
		by = own("Владелец")
	}
	err := q.updateChain(id, func(c *ChainRun) {
		x := c.stage(stage)
		x.State, x.Finished, x.Branch, x.By, x.Note, x.Until = "done", now.Unix(), answer, by, "", 0
		if x.Output = clipName(strings.TrimSpace(note), 4000); x.Output == "" {
			x.Output = answer
		}
	})
	q.kickChains()
	return err
}

/* A chain inside a chain */

const maxNested = 5

// nestedOf are the running chains that are stages of a run.
func (q *queue) nestedOf(id string) (out []string) {
	for _, c := range q.Chains {
		if c.Parent == id && c.State == "running" {
			out = append(out, c.ID)
		}
	}
	return
}

// beginNested starts a chain as a stage. Called with q locked.
func (q *queue) beginNested(run ChainRun, l *launch, s Stage, attempt int) error {
	if pluginOf(s.Template) != "" {
		return errors.New("этапом может быть только инструмент плагина с одной задачей")
	}
	depth := 1
	for up := &run; up != nil; up, depth = q.chain(up.Parent), depth+1 {
		if up.Template == l.template {
			return errors.New("цепочка не может содержать саму себя")
		}
		if up.Parent == "" {
			break
		}
	}
	if depth >= maxNested {
		return fmt.Errorf("цепочки вложены глубже %d уровней", maxNested)
	}
	l.parent, l.parentStage, l.chain, l.stage = run.ID, s.ID, "", ""
	l.name = clipName(run.Name+": "+s.title(), 120)
	l.spec.Notify, l.spec.Schedule = "", nil
	now := time.Now()
	_, err := q.newChain(l, func(db *database, ids []string) {
		for i := range db.Chains {
			if db.Chains[i].ID == run.ID {
				c := db.Chains[i]
				c.Stages = slices.Clone(c.Stages)
				x := c.stage(s.ID)
				x.State, x.Chain, x.Started, x.Attempt, x.Note, x.Error = "running", ids[0], now.Unix(), attempt, "", ""
				db.Chains[i] = c
			}
		}
	}, now)
	return err
}

// finishNested gives a stage the results of its chain, nil while it runs.
// Called with q locked.
func (q *queue) finishNested(id string, spec Stage, now time.Time) func(*StageRun) {
	c := q.chain(id)
	if c != nil && c.State == "running" {
		return nil
	}
	return func(x *StageRun) {
		x.Finished, x.Note = now.Unix(), ""
		switch {
		case c == nil:
			x.State, x.Error = "failed", "вложенная цепочка удалена"
			return
		case c.State == "cancelled":
			x.State, x.Error = "cancelled", "этап отменён"
			return
		case c.State != "done":
			x.State, x.Error = "failed", clipName(c.Error, 1000)
		default:
			x.State, x.Error = "done", ""
		}
		x.Continued = x.State == "failed" && spec.OnError == "continue"
		q.chainResult(c, x)
	}
}

// chainResult is what a chain gives: the output and the files of the stages
// nothing follows. Outputs of several make a JSON list.
func (q *queue) chainResult(c *ChainRun, x *StageRun) {
	followed := map[string]bool{}
	for _, s := range q.stagesOf(c) {
		for _, a := range s.After {
			id, _ := afterStage(a)
			followed[id] = true
		}
	}
	var last []StageRun
	for _, s := range c.Stages {
		if !followed[s.ID] && s.State == "done" && s.Kind != "notify" {
			last = append(last, s)
		}
	}
	if len(last) == 1 {
		x.Output, x.Cut, x.Full, x.Files, x.Folder = last[0].Output, last[0].Cut, last[0].Full, last[0].Files, last[0].Folder
		return
	}
	var texts []string
	for _, s := range last {
		texts = append(texts, s.Output)
		x.Files = append(x.Files, s.Files...)
		x.Cut = x.Cut || s.Cut
	}
	cut := x.Cut
	if len(texts) > 0 {
		x.setOutput(textList(texts))
		x.Cut = x.Cut || cut
	}
}

/* One stage by itself */

// onlyStage prepares a run of one stage: those before it are taken as they
// ended in the run from, the others do not run.
func (q *queue) onlyStage(l *launch, stage, from string, owner *string) error {
	q.Lock()
	defer q.Unlock()
	if len(l.spec.Stages) == 0 {
		return bad("Отдельный запуск возможен только у этапа цепочки")
	}
	i := slices.IndexFunc(l.spec.Stages, func(s Stage) bool { return s.ID == stage })
	if i < 0 {
		return bad("Этап не найден")
	}
	var src *ChainRun
	if from != "" {
		if src = q.chain(from); src == nil || owner != nil && src.Owner != *owner {
			return bad("Запуск, из которого берутся данные, не найден")
		}
	}
	s := l.spec.Stages[i]
	text, _ := json.Marshal(stageText(s))
	needs := map[string]bool{}
	for _, m := range stageRef.FindAllStringSubmatch(string(text), -1) {
		needs[m[1]] = true
	}
	if s.Merge != nil {
		for _, a := range s.After {
			id, _ := afterStage(a)
			needs[id] = true
		}
	}
	var lacks []string
	l.only, l.from, l.given, l.spec.Notify, l.spec.Schedule = stage, from, nil, "", nil
	before := ancestors(l.spec.Stages, stage)
	for _, x := range l.spec.Stages {
		r := StageRun{ID: x.ID, Name: x.Name, Kind: x.kind(), State: "skipped"}
		switch {
		case x.ID == stage:
			r.State = "waiting"
		case before[x.ID]:
			var old *StageRun
			if src != nil {
				old = src.stage(x.ID)
			}
			if old != nil && old.State == "done" {
				r = *old
				r.Name, r.Kind = x.Name, x.kind()
			} else if needs[x.ID] {
				lacks = append(lacks, "«"+x.title()+"»")
			} else {
				r.State = "done"
			}
			r.Note = "данные прошлого запуска"
			for _, a := range s.After { // it is asked for whatever was decided
				if id, branch := afterStage(a); id == x.ID && branch != "" {
					r.Branch = branch
				} else if id == x.ID && x.kind() == "confirm" {
					r.Branch = "yes"
				}
			}
		}
		l.given = append(l.given, r)
	}
	if len(lacks) > 0 {
		return bad("Нет данных этапов " + strings.Join(lacks, ", ") + ". Выполните цепочку целиком хотя бы один раз")
	}
	l.name = clipName(l.spec.Name+": "+s.title(), 120)
	return nil
}
