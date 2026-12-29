import json
import subprocess
import unittest
from run_comparison import summarize, percentile

class StatisticsTest(unittest.TestCase):
    def test_round_medians_and_tail_are_separate(self):
        runs=[dict(framework='f',scenario='s',durations_ns=[1,2,100],first_ns=[1,2,3]),dict(framework='f',scenario='s',durations_ns=[3,4,200],first_ns=[4,5,6])]
        row=summarize(runs)[0]
        self.assertEqual(row['p50_ns'],3)
        self.assertEqual(row['p95_ns'],150)
        self.assertEqual(row['first_p50_ns'],3.5)
        self.assertEqual(row['samples'],6)
    def test_nearest_rank_tail(self):
        self.assertEqual(percentile(list(range(1,101)),.95),95)

if __name__=='__main__':unittest.main()

class EnvironmentTest(unittest.TestCase):
    def test_inherited_debug_is_removed_not_set_to_zero(self):
        import os
        from unittest.mock import patch
        from run_comparison import benchmark_env
        with patch.dict(os.environ, {"PYTHONASYNCIODEBUG":"1", "GOROOT":"stale"}):
            result=benchmark_env()
            self.assertNotIn("PYTHONASYNCIODEBUG",result)
            self.assertNotIn("GOROOT",result)
            self.assertEqual(result["GOMAXPROCS"],"4")

class PeakRSSTest(unittest.TestCase):
    def test_maxrss_is_reported_in_bytes_on_every_platform(self):
        from unittest.mock import patch
        import python_runner
        usage=type("Usage",(),{"ru_maxrss":2048})()
        with patch.object(python_runner.resource,"getrusage",return_value=usage):
            for name,want in (("Darwin",2048),("Linux",2048*1024)):
                with self.subTest(platform=name),patch.object(python_runner.platform,"system",return_value=name):
                    self.assertEqual(python_runner.peak_rss_bytes(),want)

class FailureRetentionTest(unittest.TestCase):
    def run_main(self,fake_run):
        import sys,tempfile
        from pathlib import Path
        from unittest.mock import patch
        import run_comparison
        directory=tempfile.TemporaryDirectory();self.addCleanup(directory.cleanup)
        out=Path(directory.name)/"out"
        argv=["run_comparison.py","--out",str(out),"--go-runner","runner","--samples","1","--repeats","1"]
        with patch.object(sys,"argv",argv),patch.object(run_comparison,"command_output",return_value="x"),patch.object(run_comparison.platform,"platform",return_value="测试平台"),patch.object(run_comparison.subprocess,"run",fake_run):
            with self.assertRaises(Exception) as raised:run_comparison.main()
        return out,json.loads((out/"failure.json").read_text()),raised.exception
    def test_nonzero_exit(self):
        out,failure,_=self.run_main(lambda cmd,**k:subprocess.CompletedProcess(cmd,3,"","初始化失败"))
        self.assertEqual(failure["exit_code"],3)
        self.assertEqual((out/failure["stderr_file"]).read_text(),"初始化失败")
    def test_timeout_keeps_partial_output(self):
        def run(cmd,**k):raise subprocess.TimeoutExpired(cmd,k["timeout"],output="半行结果".encode(),stderr="仍在预热".encode())
        out,failure,error=self.run_main(run)
        self.assertIsInstance(error,subprocess.TimeoutExpired)
        self.assertIsNone(failure["exit_code"])
        self.assertIn("timed out",failure["error"])
        self.assertEqual((out/failure["stdout_file"]).read_text(),"半行结果")
        self.assertEqual((out/failure["stderr_file"]).read_text(),"仍在预热")
    def test_invalid_output(self):
        for stdout in ("不是 JSON","[]",'{"asyncio_debug":false,"durations_ns":[]}'):
            with self.subTest(stdout=stdout):
                out,failure,_=self.run_main(lambda cmd,**k:subprocess.CompletedProcess(cmd,0,stdout,"警告"))
                self.assertEqual(failure["exit_code"],0)
                self.assertTrue(failure["framework"] and failure["scenario"] and failure["error"])
                self.assertEqual((out/failure["stdout_file"]).read_text(),stdout)
