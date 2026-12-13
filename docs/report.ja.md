# gokaijuのレポートの読み方

[English](report.md) | 日本語

Goモジュール内で `-o` を付けて実行すると、gremlins互換のJSONレポートを保存します。次の例では `jq` を使って、生き残った変異体とその位置を表示します。

```sh
gokaiju -o report.json ./... &&
  jq -r '.files[] | .file_name as $file | .mutations[] | select(.status == "LIVED") | "\($file):\(.line):\(.column) \(.type)"' report.json
```

`file_name` はモジュールのルートからの相対パスです。`line` と `column` は演算子の位置を、`type` は[変異の種類](../README.ja.md#変異の種類)を示します。結果が表すのは[今回検査した範囲](workflow.ja.md)だけです。

例えば[サンプルの `IsAdult(age)`](../testdata/basic/basic.go) は `age >= 18` を返します。同じ位置でも、`CONDITIONALS_NEGATION` は `KILLED`、`CONDITIONALS_BOUNDARY` は `LIVED` です。後者は `>=` を `>` に変えます。5歳と20歳では違いが出ませんが、`IsAdult(18)` が真になることを確かめれば検出できます。どの入力と期待値が必要かは、位置だけでなく変異の種類を見て判断します。

## 変異体の判定

| 判定 | 意味 | 確認すること |
| --- | --- | --- |
| `LIVED` | 変異を有効にしてもテストが通りました。 | 該当の演算子を読み、変異で変わる振る舞いをテストが検証しているか確かめます。振る舞いが変わらない変異なら、テストを追加する必要はありません。 |
| `NOT COVERED` | どのテストも演算子の位置を通りませんでした。 | 同じパッケージで、その経路を通るテストを探すか追加します。 |
| `KILLED` | 変異を有効にするとテストが落ちました。 | テストが変更を検出しています。 |
| `TIMED OUT` | 変異体の実行が制限時間を超えました。 | 変異によって処理が終わらなくなったのか、実行時のタイミングに依存しているのかを確かめます。 |
| `NOT VIABLE` | 変異させたコードをコンパイルできませんでした。 | テストの穴には数えません。 |

## 集計と終了ステータス

- `test_efficacy` は、`KILLED` と `LIVED` のうち `KILLED` の割合です。
- `mutations_coverage` は、`KILLED`、`LIVED`、`NOT COVERED` のうち `KILLED` または `LIVED` の割合です。
- どちらの割合にも `TIMED OUT` と `NOT VIABLE` は含みません。`KILLED` と `LIVED` がともに0件なら、どちらの割合も0です。`mutants_total` は `KILLED`、`LIVED`、`NOT VIABLE` の合計です。全判定を数えるには `files[].mutations[]` を使います。

終了ステータス `0` は検査の完了を示します。生き残った変異体があっても `0` です。CIで生き残りを失敗扱いにしたい場合は、正常終了後にJSONの `mutants_lived` を確認してください。検査そのものが失敗した場合は[トラブルシューティング](troubleshooting.ja.md)を参照してください。
