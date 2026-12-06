package portal

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/UniPro-tech/proxmox-quota/backend/internal/pve"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func (s *Server) RunWorker(ctx context.Context) {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	drift := time.NewTicker(45 * time.Second)
	defer drift.Stop()
	const limit = 4
	running, attempted := map[int64]bool{}, map[int64]bool{}
	done := make(chan int64, limit)
	refreshed := make(chan struct{}, 1)
	refreshing := false
	var workers sync.WaitGroup
	defer workers.Wait()
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.wake:
		case <-ticker.C:
			clear(attempted)
		case id := <-done:
			delete(running, id)
		case <-drift.C:
			if !refreshing {
				refreshing = true
				workers.Add(1)
				go func() {
					defer workers.Done()
					s.refreshIdle(ctx)
					refreshed <- struct{}{}
				}()
			}
			continue
		case <-refreshed:
			refreshing = false
			continue
		}

		if len(running) == limit || ctx.Err() != nil {
			continue
		}
		ids, err := s.db.pending(ctx)
		if err != nil {
			if ctx.Err() == nil {
				slog.Error("read pending operations", "error", err)
			}
			continue
		}
		for _, id := range ids {
			if len(running) == limit {
				break
			}
			if running[id] || attempted[id] {
				continue
			}
			running[id], attempted[id] = true, true
			workers.Add(1)
			go func() {
				defer workers.Done()
				defer func() { done <- id }()
				timeout, cancel := context.WithTimeout(ctx, 40*time.Second)
				defer cancel()
				if err := s.runJob(timeout, id); err != nil && ctx.Err() == nil {
					slog.Warn("operation reconciliation", "id", id, "error", err)
				}
			}()
		}
	}
}

func (s *Server) runJob(ctx context.Context, id int64) error {
	err := s.withJob(ctx, id, func(j job, conn *pgxpool.Conn) error { return s.advanceJob(ctx, j, conn) })
	if errors.Is(err, errNotFound) || errors.Is(err, errBusy) {
		return nil
	}
	return err
}

func (s *Server) withJob(ctx context.Context, id int64, use func(job, *pgxpool.Conn) error) error {
	conn, err := s.db.db.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	var haveLock bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", id).Scan(&haveLock); err != nil {
		return err
	}
	if !haveLock {
		return errBusy
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if _, err := conn.Exec(cleanup, "SELECT pg_advisory_unlock_all()"); err != nil {
			_ = conn.Conn().Close(cleanup)
		}
	}()
	j, err := s.db.getJob(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return errNotFound
	}
	if err != nil {
		return err
	}
	return use(j, conn)
}

func (s *Server) advanceJob(ctx context.Context, j job, conn *pgxpool.Conn) error {
	switch j.State {
	case "queued":
		if retiredAction(j.Action) {
			return s.db.finish(ctx, j, "failed", "この操作の提供は終了しました", nil, j.Plan.NewVM)
		}
		return s.dispatch(ctx, j, conn)
	case "dispatching", "uncertain":
		if j.Outcome != "" {
			return s.verify(ctx, j)
		}
		if j.UPID != "" {
			return s.poll(ctx, j)
		}
		return s.recoverTask(ctx, j)
	case "running":
		return s.poll(ctx, j)
	case "verifying":
		return s.verify(ctx, j)
	}
	return nil
}

func (s *Server) dispatch(ctx context.Context, j job, conn *pgxpool.Conn) error {
	p := j.Plan
	if err := s.preflight(ctx, j); err != nil {
		var issue *problem
		if errors.As(err, &issue) && issue != errUpstream {
			return s.db.finish(ctx, j, "failed", issue.Text, nil, p.NewVM)
		}
		return s.db.jobState(ctx, j.ID, "queued", "現在の VM 構成と接続先を確認しています", "", "")
	}
	if p.Noop {
		return s.db.finish(ctx, j, "succeeded", "変更する設定はありません", nil, false)
	}
	if j.Action == "move-node" {
		status, err := s.pve.Status(ctx, p.TaskNode, p.TaskVM)
		if err != nil {
			return s.db.jobState(ctx, j.ID, "queued", "現在の HA 管理状態を確認しています", "", "")
		}
		p.Worker = "qmigrate"
		if bool(status.HA.Managed) {
			p.Worker = "hamigrate"
		}
	}
	if p.Worker == "qmclone" {
		// A clone UPID identifies its source VM. Serialize baseline collection
		// and dispatch even for templates, which have no portal_vm_locks row.
		var claimed bool
		if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock(73100603,$1::int)", p.TaskVM).Scan(&claimed); err != nil {
			return err
		}
		active := !claimed
		if claimed {
			var err error
			active, err = cloneInFlight(ctx, conn, j)
			if err != nil {
				return err
			}
		}
		if active {
			return s.db.jobState(ctx, j.ID, "queued", "同じクローン元の処理の完了を待っています", "", "")
		}
	}
	if p.Worker != "" {
		if tasks, err := s.recoveryTasks(ctx, p, 0); err == nil && len(tasks) < taskListLimit {
			p.TaskBaseline = &taskBaseline{}
			for _, task := range tasks {
				if matchesTask(p, task.UPID) && task.Principal() == s.pve.User {
					p.TaskBaseline.Since = max(p.TaskBaseline.Since, task.StartTime)
					p.TaskBaseline.UPIDs = append(p.TaskBaseline.UPIDs, task.UPID)
				}
			}
		}
	}
	if err := markDispatching(ctx, conn, j.ID, p); err != nil {
		if errors.Is(err, errChanged) {
			return s.db.finish(ctx, j, "failed", errChanged.Text, nil, p.NewVM)
		}
		return err
	}
	var upid string
	err := s.pve.Call(ctx, p.Method, p.Path, p.Params, &upid)
	switch {
	case pve.Rejected(err):
		if p.NewVM {
			return s.db.finish(ctx, j, "failed", "Proxmox VE が操作を拒否しました ("+err.Error()+")", nil, true)
		}
		return s.db.jobState(ctx, j.ID, "verifying", "Proxmox VE が操作を拒否しました ("+err.Error()+")", "", "rejected")
	case err != nil:
		return s.db.jobState(ctx, j.ID, "uncertain", "応答を取得できませんでした。タスクと VM を照合しています", "", "")
	case upid != "":
		if !matchesTask(p, upid) {
			return s.db.jobState(ctx, j.ID, "uncertain", "タスク ID を確認できません。Proxmox VE と照合しています", "", "")
		}
		return s.db.jobState(ctx, j.ID, "running", "", upid, "")
	case p.Worker != "":
		return s.db.jobState(ctx, j.ID, "uncertain", "タスク ID を取得できませんでした。Proxmox VE と照合しています", "", "")
	default:
		return s.db.jobState(ctx, j.ID, "verifying", "構成を確認しています", "", "OK")
	}
}

func (s *Server) preflight(ctx context.Context, j job) error {
	p := j.Plan
	if len(p.Requirements) > 0 {
		catalog, revision, err := s.catalog(ctx, p.PolicyRev == 0)
		if err != nil {
			return err
		}
		if revision != p.PolicyRev {
			return errChanged
		}
		if err := requireCatalog(catalog, p.Requirements); err != nil {
			return err
		}
	}
	if p.Source != nil {
		ref := p.Source
		guests, err := s.pve.Guests(ctx)
		if err != nil {
			return errUpstream
		}
		guest, err := guestNode(guests, ref.ID, ref.Template)
		if err != nil || guest.Node != ref.Node {
			return errChanged
		}
		current, err := s.pve.Config(ctx, ref.Node, ref.ID, false)
		if err != nil {
			return errUpstream
		}
		if current.Text("digest") != ref.Digest ||
			(!ref.Template && !ownsConfig(current, ref.Marker)) {
			return errChanged
		}
		if current.Text("lock") != "" {
			return errBusy
		}
	}
	return nil
}

func matchesTask(p plan, upid string) bool {
	node, worker, id, ok := pve.TaskRef(upid)
	return ok && node == p.TaskNode && worker == p.Worker && id == strconv.FormatInt(p.TaskVM, 10)
}

const taskListLimit = 100

func (s *Server) recoveryTasks(ctx context.Context, p plan, since int64) ([]pve.Task, error) {
	var tasks []pve.Task
	form := url.Values{
		"source": {"all"}, "vmid": {strconv.FormatInt(p.TaskVM, 10)}, "typefilter": {p.Worker},
		"userfilter": {strings.SplitN(s.pve.User, "!", 2)[0]}, "limit": {strconv.Itoa(taskListLimit)},
	}
	if since > 0 {
		form.Set("since", strconv.FormatInt(since, 10))
	}
	err := s.pve.Get(ctx, pve.Path("nodes", p.TaskNode, "tasks"), form, &tasks)
	return tasks, err
}

func (s *Server) recoverTask(ctx context.Context, j job) error {
	p := j.Plan
	if p.Worker == "qmclone" {
		active, err := cloneInFlight(ctx, s.db.db, j)
		if err != nil {
			return err
		}
		if active {
			return s.db.jobState(ctx, j.ID, "uncertain", "同じクローン元の処理を確認しています", "", "")
		}
	}
	if baseline := p.TaskBaseline; p.Worker != "" && baseline != nil {
		if tasks, err := s.recoveryTasks(ctx, p, baseline.Since); err == nil && len(tasks) < taskListLimit {
			matches := map[string]bool{}
			for _, task := range tasks {
				if !matchesTask(p, task.UPID) || task.Principal() != s.pve.User || task.StartTime < baseline.Since || slices.Contains(baseline.UPIDs, task.UPID) {
					continue
				}
				assigned, err := s.db.taskAssigned(ctx, task.UPID)
				if err != nil {
					return err
				}
				if !assigned {
					matches[task.UPID] = true
				}
			}
			if len(matches) == 1 {
				for upid := range matches {
					return s.db.jobState(ctx, j.ID, "running", "Proxmox VE のタスクを再検出しました", upid, "")
				}
			}
		}
	}
	// An inventory observation alone cannot prove that a lost request will
	// not allocate resources later. Keep the reservation until a task is known.
	return s.db.jobState(ctx, j.ID, "uncertain", "処理結果を照合中です。予約枠を保持しています。必要に応じて管理者に確認してください", "", "")
}

func (s *Server) resolveDispatch(ctx context.Context, id int64, note string) error {
	return s.withJob(ctx, id, func(j job, _ *pgxpool.Conn) error {
		if (j.State != "uncertain" && j.State != "dispatching") || j.UPID != "" || j.Outcome != "" {
			return errChanged
		}
		message := "管理者が Proxmox VE と照合しました: " + note
		guest, config, err := s.liveVM(ctx, j.VM)
		if errors.Is(err, errNoGuest) && (j.Plan.NewVM || j.Plan.DeleteVM) && s.missingAndClean(ctx, j) {
			return s.db.finish(ctx, j, "failed", message, nil, true)
		}
		if err != nil || config.Text("lock") != "" {
			return unmeasurableVM(j.VMID)
		}
		observed, err := s.observe(ctx, j.VM, guest, config)
		if err != nil {
			return unmeasurableVM(j.VMID)
		}
		return s.db.finish(ctx, j, "failed", message, &observed, false)
	})
}

func (s *Server) poll(ctx context.Context, j job) error {
	task, err := s.pve.Task(ctx, j.UPID)
	if err != nil {
		return s.db.jobState(ctx, j.ID, "uncertain", "タスクの状態を確認しています", "", "")
	}
	if task.Status != "stopped" || task.Exit == "" {
		return s.db.jobState(ctx, j.ID, "running", "Proxmox VE で処理中", "", "")
	}
	return s.db.jobState(ctx, j.ID, "verifying", "タスクの結果と VM 構成を確認しています", "", task.Exit)
}

func (s *Server) missingAndClean(ctx context.Context, j job) bool {
	// Cluster resources can omit unauthorized or recently migrated guests.
	// nextid with an explicit VM ID independently verifies that the ID is free.
	var free any
	id := strconv.FormatInt(j.VMID, 10)
	if err := s.pve.Get(ctx, "/cluster/nextid", url.Values{"vmid": {id}}, &free); err != nil {
		return false
	}
	if !j.Plan.NewVM {
		return true
	}
	checked := map[string]bool{}
	for _, req := range j.Plan.Requirements {
		r := req.Resource
		if r.Kind != "storage" || r.Node != j.Plan.TargetNode || req.Content != "images" || checked[r.ID] {
			continue
		}
		checked[r.ID] = true
		vols, err := s.pve.Volumes(ctx, r.Node, r.ID, "images", j.VMID)
		if err != nil {
			return false
		}
		for _, v := range vols {
			if v.VMID == j.VMID {
				return false
			}
		}
	}
	return true
}

func (s *Server) verify(ctx context.Context, j job) error {
	p := j.Plan
	result := "succeeded"
	message := "完了しました"
	if j.Outcome != "OK" {
		result, message = "failed", "Proxmox VE の操作が失敗しました。詳細はタスク ID で確認できます"
		switch {
		case j.Outcome == "rejected":
			message = j.Message
		case strings.HasPrefix(j.Outcome, "KVM virtualisation configured, but not available"):
			message = "このノードでは KVM を利用できません。ハードウェアの実行方式をソフトウェアエミュレーションに変更してください"
		}
	}
	wait := func(reason string) error {
		return s.db.jobState(ctx, j.ID, "uncertain", reason, "", "")
	}
	guest, config, err := s.liveVM(ctx, j.VM)
	if errors.Is(err, errNoGuest) && (p.DeleteVM || p.NewVM && result == "failed") && s.missingAndClean(ctx, j) {
		return s.db.finish(ctx, j, result, message, nil, true)
	}
	if err != nil || config.Text("lock") != "" {
		return wait("タスク終了後の VM 構成を確認しています")
	}
	observed, err := s.observe(ctx, j.VM, guest, config)
	if err != nil {
		return wait("仮想ディスクと割り当てを確認しています。" + err.Error())
	}
	if result == "succeeded" {
		if p.DeleteVM || guest.Node != p.TargetNode || p.Minimum.remaining(observed.Allocation) != (Allocation{}) {
			return wait("処理結果が VM 構成に反映されるのを待っています")
		}
		if j.Action == "move-disk" && volumeStorage(driveVolume(config.Text(p.Params.Get("disk")))) != p.Params.Get("storage") {
			return wait("移動先の仮想ディスクを確認しています")
		}
		if j.Action == "virtualization" && usesSoftwareEmulation(observed.Current) != (p.Params.Get("kvm") == "0") {
			return wait("変更後の実行方式を確認しています")
		}
	}
	return s.db.finish(ctx, j, result, message, &observed, false)
}

func (s *Server) refreshIdle(ctx context.Context) {
	timeout, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	vms, err := allVMs(timeout, s.db.db, 0)
	if err != nil {
		return
	}
	guests, err := s.pve.Guests(timeout)
	if err != nil {
		return
	}
	for _, vm := range vms {
		if timeout.Err() != nil {
			break
		}
		if vm.State != "active" || vm.Busy {
			continue
		}
		guest, err := guestNode(guests, vm.ID, false)
		if err != nil {
			continue
		}
		config, err := s.pve.Config(timeout, guest.Node, vm.ID, false)
		if err != nil || !ownsConfig(config, vm.Marker) || config.Text("lock") != "" {
			continue
		}
		if state, err := s.observe(timeout, vm, guest, config); err == nil {
			_ = s.db.idleSync(timeout, vm, state)
		}
	}
}
