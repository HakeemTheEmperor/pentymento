# Run the benchmarks on AWS

The whole run on the benchmark machine, step by step: from launching the instance to copying the results back and terminating it. What is measured, and why, is in [bench/README.md](../bench/README.md).

The machine is an `i4i.2xlarge` in us-east-1, at about $0.69 an hour while it runs. Nothing else costs much: the harness deletes what it writes to the bucket. Terminate the instance as soon as you are done (step 12).

Commands marked **PowerShell** run on your PC; every other command runs on the instance. Words in angle brackets, such as `<public-ip>`, stand for your own value: replace them, brackets included, because bash reads `<` and `>` as redirections.

## Before the first run (once)

These are already in place if you have run the benchmarks before.

- **Budget alert.** Billing → **Budgets** → **Create budget** → **Cost budget**: $15 monthly, with email alerts at 50%, 80% and 100%.
- **Bucket.** An S3 bucket in us-east-1, with no versioning and no lifecycle rules.
- **Role.** An IAM role for EC2 named `pentym-bench`, allowing `s3:ListBucket`, `s3:GetObject`, `s3:PutObject`, `s3:DeleteObject` and `s3:AbortMultipartUpload` on the bucket.
- **Key pair.** `pentym-bench`, made from your `id_ed25519` key.
- **Security group.** `pentym-bench`, with one inbound rule: SSH, port 22, from your IP.

## 1. Check the security group still allows your IP

Home IPs change. In the EC2 console (region us-east-1, top right): **Network & Security** → **Security Groups** → `pentym-bench` → **Inbound rules**. The one rule's source is an IP ending in `/32`.

Your current IP, in **PowerShell**:

```powershell
(Invoke-RestMethod https://checkip.amazonaws.com).Trim()
```

If they differ: **Edit inbound rules** → **Source**: **My IP** → **Save rules**.

## 2. Launch the instance

EC2 → **Launch instance**:

| Setting | Value |
| --- | --- |
| Name | `pentym-bench` |
| AMI | Ubuntu Server 24.04 LTS, 64-bit (x86) |
| Instance type | `i4i.2xlarge` |
| Key pair | `pentym-bench` |
| Network settings | **Select existing security group** → `pentym-bench` |
| Storage | Root volume 30 GiB gp3. The 1,875 GB NVMe comes with the instance and needs no setting |
| Advanced details → IAM instance profile | `pentym-bench` |

Launch it, and copy its **Public IPv4 address** from the instance's page.

## 3. Connect

In **PowerShell**:

```powershell
ssh -o ServerAliveInterval=60 -i $HOME\.ssh\id_ed25519 ubuntu@<public-ip>
```

`ServerAliveInterval` keeps an idle connection from dropping.

## 4. Start tmux and get the code

Everything from here runs inside tmux, so a run goes on when the connection drops.

```bash
tmux new -s bench
git clone https://github.com/HakeemTheEmperor/pentymento.git
cd pentymento
git checkout <branch>    # the branch under test; leave this out for main
```

## 5. Find the NVMe disk

```bash
lsblk
```

Find the disk of **about 1.7T** with no mountpoint and no partitions. Its name changes between instances: it has been `nvme0n1`, with the 30G root disk as `nvme1n1`. **Never pick the root disk** (the one with partitions mounted on `/`): the next step formats the disk you name.

## 6. Prepare the machine (about 10 minutes)

With the name from step 5:

```bash
sudo BENCH_NVME=/dev/nvme0n1 bash bench/bootstrap.sh
```

It should end back at the prompt without an error. Then check the disk is mounted where the harness expects it:

```bash
df -h /mnt/nvme
```

It shows the NVMe device, about 1.7T, on `/mnt/nvme`.

## 7. Settings

```bash
cp bench/bench.env.example bench/bench.env
nano bench/bench.env
```

Set `BENCH_S3_BUCKET=` to the bucket's name. The region is already `us-east-1`, and `BENCH_DATA=/mnt/nvme` matches step 6. In nano, **Ctrl+O** then **Enter** saves, and **Ctrl+X** exits. Check:

```bash
grep BENCH_S3 bench/bench.env
```

## 8. Check the role and the bucket

```bash
sudo snap install aws-cli --classic
aws sts get-caller-identity       # the Arn contains assumed-role/pentym-bench
. bench/bench.env                 # sets BENCH_S3_BUCKET in this shell
aws s3 ls "s3://$BENCH_S3_BUCKET" # no output and no error: it works
```

## 9. Roles and users

```bash
sudo make bench-setup
```

## 10. The small check (about 15 minutes)

Every scenario at small scale, on the real machine and bucket, before paying for hours of the full run:

```bash
sudo make bench SCALE=small BENCH_OUT=/tmp/check
grep -c '"failure"' /tmp/check/raw.jsonl     # must print 0
```

If it prints anything but 0, stop: don't debug on the paid machine. Get what went wrong (see [When a run fails](#when-a-run-fails)) and terminate the instance (step 12) while it is fixed.

## 11. The measurements

One command per part of the run, one after the other. `BENCHARGS` picks the part; `BENCH_OUT` names its results directory:

```bash
sudo make bench BENCHARGS="--engines mongodb --metrics 1,3 --runs 1" BENCH_OUT=bench/results/mongo-13
sudo make bench BENCHARGS="--metrics 2,4 --runs 1" BENCH_OUT=bench/results/all-24
```

| Flag | Chooses |
| --- | --- |
| `--metrics 1,3` | The metrics from [bench/README.md](../bench/README.md#what-is-measured): 1 peak memory, 2 storage, 3 undo time, 4 overhead, 5 capture lag |
| `--engines postgres` | `postgres`, `mongodb` or both (the default) |
| `--tools pentym,pbm` | Some of `pentym`, `baseline`, `pgbackrest`, `walg` and `pbm`; all by default |
| `--runs 1` | Runs per measurement; the published method is 3 (the default) |

Leave out `BENCHARGS` for everything. Every log line starts with the time, and each measurement prints its line as it finishes: a `FAILED` line is worth sending straight away rather than at the end.

**Leaving it running.** Detach from tmux with **Ctrl-b** then **d**; you can close your laptop. To come back, connect (step 3), then:

```bash
tmux attach -t bench
```

If tmux says there is no session, `pgrep -af "harness run"` shows whether the run is still going. To scroll back in tmux: **Ctrl-b** then **[**, the arrow keys or PgUp, and **q** to leave.

## 12. Copy the results back, then terminate

On the instance:

```bash
sudo chown -R ubuntu ~/pentymento/bench/results
```

In **PowerShell**, from the repository's folder on your PC, once per results directory:

```powershell
scp -i $HOME\.ssh\id_ed25519 -r ubuntu@<public-ip>:pentymento/bench/results/mongo-13 .\bench\results\
```

Check the directories are on your PC. Then check the bucket is empty, on the instance; this prints nothing:

```bash
cd ~/pentymento && . bench/bench.env && aws s3 ls "s3://$BENCH_S3_BUCKET" --recursive
```

Then, in the EC2 console: the instance → **Instance state** → **Terminate instance**. Stopping is not enough, and a stop erases the NVMe as well. Terminating is what ends the charges.

On your PC, `make bench-report` writes each directory's `summary.md` and the README's "By the numbers".

## When a run fails

Each failure is one line of `raw.jsonl` in the run's directory:

```bash
grep '"failure"' <results-dir>/raw.jsonl
```

The logs of pentym's agent and the restores are in `<results-dir>/logs/`. The daemons' logs:

```bash
sudo journalctl -u pbm-agent --no-pager --since "<time>" | grep -v agentCheckup | tail -n 200
sudo tail -n 200 /var/log/mongodb/mongod.log
sudo grep -E "ERROR|WARN" /var/log/pgbackrest/*.log | tail -n 30
```

To take a whole directory, in **PowerShell**:

```powershell
scp -i $HOME\.ssh\id_ed25519 -r ubuntu@<public-ip>:<results-dir> .\bench-failure
```

The NVMe and the logs go with the instance when it is terminated, so take what you need first.
